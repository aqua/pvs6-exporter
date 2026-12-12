// Command pvs6-exporter is a Prometheus exporter for SunPower PVS6 supervisors
// running SunStrong firmware. It polls the device on its own schedule and
// serves the latest readings on /metrics.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/aqua/pvs6-exporter/internal/collector"
	"github.com/aqua/pvs6-exporter/internal/pvs"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// minInterval protects the PVS from aggressive polling.
const minInterval = 5 * time.Second

type config struct {
	listen       string
	pvsURL       string
	serial       string
	serialCache  string
	interval     time.Duration
	timeout      time.Duration
	maxStaleness time.Duration
	insecure     bool
	unmapped     bool
	logLevel     string
	showVersion  bool
}

// env reads $PVS6_EXPORTER_<NAME>; an empty value counts as unset.
func env(name string) (string, bool) {
	v := os.Getenv("PVS6_EXPORTER_" + name)
	return v, v != ""
}

// envDefault returns $PVS6_EXPORTER_<NAME> or def.
func envDefault(name, def string) string {
	if v, ok := env(name); ok {
		return v
	}
	return def
}

// envParser collects errors from malformed environment values so they are
// reported instead of silently ignored.
type envParser struct{ errs []error }

func (p *envParser) duration(name string, def time.Duration) time.Duration {
	v, ok := env(name)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		p.errs = append(p.errs, fmt.Errorf("PVS6_EXPORTER_%s: %w", name, err))
		return def
	}
	return d
}

func (p *envParser) bool(name string, def bool) bool {
	v, ok := env(name)
	if !ok {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	}
	p.errs = append(p.errs, fmt.Errorf("PVS6_EXPORTER_%s: invalid boolean %q", name, v))
	return def
}

func defaultSerialCache() string {
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "pvs6-exporter", "serial")
	}
	return ""
}

func parseFlags(args []string) (*config, error) {
	c := &config{}
	ep := &envParser{}
	envDuration, envBool := ep.duration, ep.bool
	fs := flag.NewFlagSet("pvs6-exporter", flag.ContinueOnError)
	fs.StringVar(&c.listen, "web-listen-address", envDefault("LISTEN_ADDRESS", ":9110"), "Address to serve /metrics on. Env: PVS6_EXPORTER_LISTEN_ADDRESS")
	fs.StringVar(&c.pvsURL, "pvs-url", envDefault("PVS_URL", "https://172.27.153.1"), "Base URL of the PVS6 (LAN/installer port). Env: PVS6_EXPORTER_PVS_URL")
	fs.StringVar(&c.serial, "pvs-serial", envDefault("SERIAL", ""), "PVS6 serial number (the password is its last 5 characters). If empty, it is read from the device and cached. Env: PVS6_EXPORTER_SERIAL")
	fs.StringVar(&c.serialCache, "pvs-serial-cache", envDefault("SERIAL_CACHE", defaultSerialCache()), "File to cache a device-fetched serial in; empty disables on-disk caching. Env: PVS6_EXPORTER_SERIAL_CACHE")
	fs.DurationVar(&c.interval, "pvs-poll-interval", envDuration("POLL_INTERVAL", 30*time.Second), fmt.Sprintf("How often to poll the PVS (minimum %s). The PVS itself scans devices about every 30s. Env: PVS6_EXPORTER_POLL_INTERVAL", minInterval))
	fs.DurationVar(&c.timeout, "pvs-timeout", envDuration("TIMEOUT", 20*time.Second), "Per-request HTTP timeout. Env: PVS6_EXPORTER_TIMEOUT")
	fs.DurationVar(&c.maxStaleness, "pvs-max-staleness", envDuration("MAX_STALENESS", 0), "Stop exporting an endpoint's data this long after its last successful poll (0 = 3 x poll interval). Env: PVS6_EXPORTER_MAX_STALENESS")
	fs.BoolVar(&c.insecure, "pvs-insecure-skip-verify", envBool("INSECURE_SKIP_VERIFY", true), "Skip TLS verification (the PVS uses a self-signed certificate). Env: PVS6_EXPORTER_INSECURE_SKIP_VERIFY")
	fs.BoolVar(&c.unmapped, "collector-unmapped-fields", envBool("UNMAPPED_FIELDS", true), "Also export numeric fields that have no dedicated metric, as generic series. Env: PVS6_EXPORTER_UNMAPPED_FIELDS")
	fs.StringVar(&c.logLevel, "log-level", envDefault("LOG_LEVEL", "info"), "Log level: debug, info, warn, error. Env: PVS6_EXPORTER_LOG_LEVEL")
	fs.BoolVar(&c.showVersion, "version", false, "Print version and exit.")
	if err := errors.Join(ep.errs...); err != nil {
		return nil, err
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if c.showVersion {
		return c, nil
	}
	if c.interval < minInterval {
		return nil, fmt.Errorf("-pvs-poll-interval %s is below the minimum %s", c.interval, minInterval)
	}
	if c.maxStaleness == 0 {
		c.maxStaleness = 3 * c.interval
	}
	if c.serial != "" {
		if _, err := pvs.PasswordFromSerial(c.serial); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func newLogger(level string) (*slog.Logger, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("invalid -log-level %q", level)
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l})), nil
}

func main() {
	cfg, err := parseFlags(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if cfg.showVersion {
		fmt.Println("pvs6-exporter", version)
		return
	}
	log, err := newLogger(cfg.logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := run(cfg, log); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

func run(cfg *config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	src := &pvs.SerialSource{Static: cfg.serial, CacheFile: cfg.serialCache}
	var poller *collector.Poller
	client, err := pvs.New(pvs.Config{
		BaseURL:            cfg.pvsURL,
		Serial:             src,
		Timeout:            cfg.timeout,
		InsecureSkipVerify: cfg.insecure,
		OnLogin:            func(err error) { poller.RecordLogin(err) },
	})
	if err != nil {
		return err
	}
	// A full cycle is three requests plus a possible login and retry.
	poller = collector.NewPoller(client, cfg.interval, 6*cfg.timeout, log)

	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collector.New(poller, collector.Options{MaxStaleness: cfg.maxStaleness, UnmappedFields: cfg.unmapped}),
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		collectors.NewBuildInfoCollector(),
	)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError)}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>PVS6 exporter</title></head><body><h1>PVS6 exporter</h1><p><a href="/metrics">Metrics</a></p></body></html>`)
	})
	srv := &http.Server{Addr: cfg.listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go poller.Run(ctx)

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "address", cfg.listen, "pvs", cfg.pvsURL, "interval", cfg.interval, "version", version)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
