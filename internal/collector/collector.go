package collector

import (
	"sort"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aqua/pvs6-exporter/internal/pvs"
)

// Options controls what the Collector exports.
type Options struct {
	// MaxStaleness is how long a successful endpoint result is still exported
	// after later polls fail. Older data is dropped rather than served stale.
	MaxStaleness time.Duration
	// UnmappedFields exports numeric fields/vars that have no dedicated
	// metric as generic *_field_value / *_var_value series.
	UnmappedFields bool
}

// Collector is a prometheus.Collector serving a Poller's latest Snapshot.
type Collector struct {
	poller *Poller
	opts   Options
	now    func() time.Time
	mono   *monotonic
}

// New builds a Collector.
func New(p *Poller, opts Options) *Collector {
	return &Collector{poller: p, opts: opts, now: time.Now, mono: newMonotonic()}
}

// Describe is intentionally empty: the set of series depends on what the
// device reports, so this is an "unchecked" collector.
func (c *Collector) Describe(chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	s := c.poller.Snapshot()
	now := c.now()
	fresh := func(at time.Time) bool {
		return !at.IsZero() && (c.opts.MaxStaleness <= 0 || now.Sub(at) <= c.opts.MaxStaleness)
	}

	c.collectSelf(ch, s)
	if s.Devices != nil && fresh(s.DevicesAt) {
		c.collectDevices(ch, s)
	}
	if s.Vars != nil && fresh(s.VarsAt) {
		c.collectVars(ch, s.Vars)
	}
	if s.Comm != nil && fresh(s.CommAt) {
		c.collectComm(ch, s.Comm)
	}
}

func emit(ch chan<- prometheus.Metric, d *prometheus.Desc, t prometheus.ValueType, v float64, labels ...string) {
	ch <- prometheus.MustNewConstMetric(d, t, v, labels...)
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (c *Collector) collectSelf(ch chan<- prometheus.Metric, s Snapshot) {
	emit(ch, descInterval, gauge, c.poller.Interval().Seconds())
	emit(ch, descLogins, counter, float64(s.LoginOK), "success")
	emit(ch, descLogins, counter, float64(s.LoginFailed), "failure")
	dl := s.Status[EndpointDeviceList]
	emit(ch, descUp, gauge, b2f(!dl.LastAttempt.IsZero() && dl.Err == nil))
	for _, ep := range Endpoints {
		st, ok := s.Status[ep]
		if !ok {
			continue
		}
		emit(ch, descPollSuccess, gauge, b2f(st.Err == nil), ep)
		emit(ch, descPollDuration, gauge, st.Duration.Seconds(), ep)
		emit(ch, descPollErrors, counter, float64(st.Errors), ep)
		if !st.LastSuccess.IsZero() {
			emit(ch, descLastSuccess, gauge, float64(st.LastSuccess.UnixNano())/1e9, ep)
		}
	}
}

func (c *Collector) collectDevices(ch chan<- prometheus.Metric, s Snapshot) {
	present := map[string]bool{}
	counts := map[[2]string]int{}
	var newest time.Time

	for _, d := range s.Devices.Devices {
		id, typ := d.Serial(), d.Type()
		if id == "" {
			continue
		}
		present[id] = true
		counts[[2]string{typ, d.State()}]++
		if t, ok := d.Time("CURTIME"); ok && t.After(newest) {
			newest = t
		}

		mode := ""
		if typ == pvs.DeviceTypeMeter {
			mode = d.MeterMode()
		}
		hw := d.Str("hw_version")
		if hw == "" {
			hw = d.Str("HWVER")
		}
		modSN := d.Str("module_serial")
		if modSN == "" {
			modSN = d.Str("MOD_SN")
		}
		sku := d.Str("module_sku")
		if sku == "" {
			sku = d.Str("NMPLT_SKU")
		}
		emit(ch, descDeviceInfo, gauge, 1, id, typ, d.Str("TYPE"), d.Str("MODEL"), d.Str("DESCR"),
			d.Str("SWVER"), hw, modSN, sku, d.Str("PANEL"), d.Str("interface"), mode)
		emit(ch, descDeviceState, gauge, b2f(d.State() == "working"),
			id, typ, d.Str("MODEL"), d.State(), d.Str("SWVER"), d.Str("TYPE"))
		emit(ch, descDevicePresent, gauge, 1, id, typ)
		if age, ok := d.DataAge(); ok {
			emit(ch, descDeviceDataAge, gauge, age.Seconds(), id, typ)
		}

		var specs []fieldSpec
		var base []string
		switch typ {
		case pvs.DeviceTypeInverter:
			specs, base = inverterSpecs, []string{id}
		case pvs.DeviceTypeMeter:
			specs, base = meterSpecs, []string{id, mode}
		case pvs.DeviceTypeSupervisor:
			specs, base = supervisorSpecs, []string{id}
		}
		// An inverter that stops communicating (e.g. disconnected) goes to
		// STATE=error but devices/list keeps repeating its last readings.
		// Exporting those would show a dead panel producing normally, so
		// only cumulative totals are kept for non-working inverters.
		stale := typ == pvs.DeviceTypeInverter && d.State() != "working"
		used := emitFieldSpecs(ch, d, specs, base, stale, c.mono)
		if c.opts.UnmappedFields {
			emitUnmapped(ch, d, used)
		}
	}

	for id, typ := range s.Seen {
		if !present[id] {
			emit(ch, descDevicePresent, gauge, 0, id, typ)
		}
	}
	for k, n := range counts {
		emit(ch, descDevices, gauge, float64(n), k[0], k[1])
	}
	if !newest.IsZero() && !s.DevicesAt.IsZero() {
		emit(ch, descClockOffset, gauge, newest.Sub(s.DevicesAt).Seconds())
	}
}

// emitFieldSpecs emits one sample per spec whose field is present and numeric
// and returns the set of fields consumed. Absent fields (e.g. an inverter
// asleep at night) produce no sample rather than a misleading zero. If
// cumulativeOnly is set, only cumulative specs are emitted; the other fields
// are still reported as consumed so they do not reappear as unmapped.
// Cumulative values pass through mono (if non-nil) to absorb small device-side
// counter regressions.
func emitFieldSpecs(ch chan<- prometheus.Metric, d pvs.Device, specs []fieldSpec, base []string, cumulativeOnly bool, mono *monotonic) map[string]bool {
	used := map[string]bool{}
	for _, sp := range specs {
		for _, f := range sp.fields {
			used[f] = true
		}
		if cumulativeOnly && !sp.cumulative {
			continue
		}
		for _, f := range sp.fields {
			v, ok := d.Float(f)
			if !ok {
				continue
			}
			labels := append(append([]string{}, base...), sp.extra...)
			x := scaled(v, sp.scale)
			if sp.cumulative && mono != nil {
				x = mono.apply(sp.fam.desc.String()+"\x00"+strings.Join(labels, "\x00"), x)
			}
			emit(ch, sp.fam.desc, sp.fam.typ, x, labels...)
			break
		}
	}
	return used
}

func emitUnmapped(ch chan<- prometheus.Metric, d pvs.Device, used map[string]bool) {
	keys := make([]string, 0, len(d.Fields))
	for k := range d.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if used[k] || deviceIdentityFields[k] {
			continue
		}
		if v, ok := numeric(d.Fields[k]); ok {
			emit(ch, descDeviceField, gauge, v, d.Serial(), d.Type(), k)
		}
	}
}

// numeric parses numbers and JSON booleans.
func numeric(s string) (float64, bool) {
	switch s {
	case "true":
		return 1, true
	case "false":
		return 0, true
	}
	return pvs.ParseFloat(s)
}

func (c *Collector) collectVars(ch chan<- prometheus.Metric, v pvs.Vars) {
	used := map[string]bool{livedataTimeVar: true}
	for _, sp := range varSpecs {
		used[sp.name] = true
		if x, ok := v.Float(sp.name); ok {
			emit(ch, sp.fam.desc, sp.fam.typ, scaled(x, sp.scale))
		}
	}

	lt, ok := v.Float(livedataTimeVar)
	live := ok && lt != 0
	if _, has := v[livedataTimeVar]; has {
		emit(ch, descLivedataAvailable, gauge, b2f(live))
	}
	for _, sp := range livedataSpecs {
		used[sp.name] = true
		if !live {
			continue
		}
		if x, ok := v.Float(sp.name); ok {
			emit(ch, sp.fam.desc, sp.fam.typ, scaled(x, sp.scale))
		}
	}

	if _, has := v["/sys/info/serialnum"]; has {
		labels := make([]string, len(systemInfoLabels))
		for i, name := range systemInfoLabels {
			labels[i] = v[name]
		}
		emit(ch, descSystemInfo, gauge, 1, labels...)
	}

	names := make([]string, 0, len(v))
	for k := range v {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		if sensitiveVar(name) {
			continue
		}
		if iface, ok := netIfStateVar(name); ok {
			emit(ch, descNetIfState, gauge, 1, iface, v[name])
			continue
		}
		if !c.opts.UnmappedFields || used[name] ||
			strings.HasPrefix(name, "/sys/info/") ||
			// Per-device vars (/sys/devices/meter/N, /sys/devices/inverter/N;
			// the latter only exist while inverters are awake) duplicate
			// devices/list, which refreshes more often.
			strings.HasPrefix(name, "/sys/devices/") {
			continue
		}
		if x, ok := numeric(v[name]); ok {
			emit(ch, descVarValue, gauge, x, name)
		}
	}
}

// netIfStateVar matches /net/<iface>/state.
func netIfStateVar(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "/net/")
	if !ok {
		return "", false
	}
	iface, ok := strings.CutSuffix(rest, "/state")
	if !ok || iface == "" || strings.Contains(iface, "/") {
		return "", false
	}
	return iface, true
}

func (c *Collector) collectComm(ch chan<- prometheus.Metric, ci *pvs.CommInterfaces) {
	for _, it := range ci.Interfaces {
		name := it.Name()
		if name == "" {
			continue
		}
		labels := make([]string, len(commInfoLabels))
		for i, l := range commInfoLabels {
			labels[i] = it.Fields[l]
		}
		emit(ch, descCommInfo, gauge, 1, labels...)
		if inet, ok := it.Fields["internet"]; ok {
			emit(ch, descCommInternet, gauge, b2f(strings.EqualFold(inet, "up")), name)
		}
		keys := make([]string, 0, len(it.Fields))
		for k := range it.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "interface" || sensitiveVar(k) {
				continue
			}
			if x, ok := numeric(it.Fields[k]); ok {
				emit(ch, descCommValue, gauge, x, name, k)
			}
		}
	}
	if inet, ok := ci.System["internet"]; ok {
		emit(ch, descCommInternet, gauge, b2f(strings.EqualFold(inet, "up")), "system")
	}
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}
