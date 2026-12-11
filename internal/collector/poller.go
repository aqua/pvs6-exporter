// Package collector polls a PVS on its own schedule and exposes the latest
// results as Prometheus metrics. Scrapes never touch the device.
package collector

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/aqua/pvs6-exporter/internal/pvs"
)

// Endpoint names used in exporter self-metrics.
const (
	EndpointDeviceList     = "devices_list"
	EndpointVars           = "vars"
	EndpointCommInterfaces = "communication_interfaces"
)

// Endpoints lists all polled endpoints, in poll order.
var Endpoints = []string{EndpointDeviceList, EndpointVars, EndpointCommInterfaces}

// varsCacheID is the VarServer cache name this exporter creates.
const varsCacheID = "pvs6exporter"

// API is the subset of *pvs.Client used by the poller (an interface so tests
// can substitute fakes).
type API interface {
	DeviceList(context.Context) (*pvs.DeviceList, error)
	VarsCached(ctx context.Context, cacheID, match string) (pvs.Vars, error)
	CommInterfaces(context.Context) (*pvs.CommInterfaces, error)
}

// EndpointStatus records the outcome of polling one endpoint.
type EndpointStatus struct {
	LastAttempt time.Time // host clock
	LastSuccess time.Time // host clock; zero if never
	Duration    time.Duration
	Err         error
	Errors      uint64 // cumulative failures
}

// Snapshot is the most recent data from the device plus poll bookkeeping.
// Data fields hold the last *successful* result of each endpoint.
type Snapshot struct {
	Devices     *pvs.DeviceList
	DevicesAt   time.Time // host time devices were fetched
	Vars        pvs.Vars
	VarsAt      time.Time
	Comm        *pvs.CommInterfaces
	CommAt      time.Time
	Status      map[string]EndpointStatus
	LoginOK     uint64
	LoginFailed uint64
	// Seen maps device_id -> device_type for every device observed since
	// start, so devices that drop out of devices/list can be reported absent.
	Seen map[string]string
}

// Poller periodically polls the PVS and keeps a Snapshot.
type Poller struct {
	api      API
	interval time.Duration
	timeout  time.Duration
	log      *slog.Logger
	now      func() time.Time

	mu   sync.RWMutex
	snap Snapshot
}

// NewPoller builds a Poller. timeout bounds one full poll cycle.
func NewPoller(api API, interval, timeout time.Duration, log *slog.Logger) *Poller {
	if log == nil {
		log = slog.Default()
	}
	return &Poller{
		api:      api,
		interval: interval,
		timeout:  timeout,
		log:      log,
		now:      time.Now,
		snap: Snapshot{
			Status: map[string]EndpointStatus{},
			Seen:   map[string]string{},
		},
	}
}

// Interval returns the poll interval.
func (p *Poller) Interval() time.Duration { return p.interval }

// RecordLogin is a pvs.Config.OnLogin hook that counts logins.
func (p *Poller) RecordLogin(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.snap.LoginFailed++
		p.log.Warn("PVS login failed", "err", err)
		return
	}
	p.snap.LoginOK++
	p.log.Debug("PVS login succeeded")
}

// Run polls immediately and then every interval until ctx is done.
func (p *Poller) Run(ctx context.Context) {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		p.PollOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PollOnce polls every endpoint once, sequentially.
func (p *Poller) PollOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	p.poll(EndpointDeviceList, func() error {
		dl, err := p.api.DeviceList(ctx)
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.snap.Devices, p.snap.DevicesAt = dl, p.now()
		for _, d := range dl.Devices {
			if id := d.Serial(); id != "" {
				p.snap.Seen[id] = d.Type()
			}
		}
		p.mu.Unlock()
		return nil
	})
	p.poll(EndpointVars, func() error {
		// One cached query covering every namespace; ~80 vars on a PVS6.
		v, err := p.api.VarsCached(ctx, varsCacheID, "/")
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.snap.Vars, p.snap.VarsAt = v, p.now()
		p.mu.Unlock()
		return nil
	})
	p.poll(EndpointCommInterfaces, func() error {
		ci, err := p.api.CommInterfaces(ctx)
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.snap.Comm, p.snap.CommAt = ci, p.now()
		p.mu.Unlock()
		return nil
	})
}

func (p *Poller) poll(endpoint string, fn func() error) {
	start := p.now()
	err := fn()
	dur := p.now().Sub(start)

	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.snap.Status[endpoint]
	st.LastAttempt, st.Duration, st.Err = start, dur, err
	if err != nil {
		st.Errors++
		p.log.Warn("poll failed", "endpoint", endpoint, "err", err, "duration", dur)
	} else {
		st.LastSuccess = start
		p.log.Debug("poll ok", "endpoint", endpoint, "duration", dur)
	}
	p.snap.Status[endpoint] = st
}

// Snapshot returns a copy of the current snapshot. Data pointers are shared but
// never mutated after being stored.
func (p *Poller) Snapshot() Snapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s := p.snap
	s.Status = make(map[string]EndpointStatus, len(p.snap.Status))
	for k, v := range p.snap.Status {
		s.Status[k] = v
	}
	s.Seen = make(map[string]string, len(p.snap.Seen))
	for k, v := range p.snap.Seen {
		s.Seen[k] = v
	}
	return s
}
