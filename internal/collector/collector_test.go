package collector

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/aqua/pvs6-exporter/internal/pvs"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fixedNow is the host time of every test poll. The fixture's device CURTIME
// is 2026-06-21T20:00:00Z, so the expected clock offset is -30s.
var fixedNow = time.Date(2026, 6, 21, 20, 0, 30, 0, time.UTC)

type fakeAPI struct {
	devices *pvs.DeviceList
	vars    pvs.Vars
	comm    *pvs.CommInterfaces
	errs    map[string]error // endpoint -> error to return
}

func (f *fakeAPI) DeviceList(context.Context) (*pvs.DeviceList, error) {
	return f.devices, f.errs[EndpointDeviceList]
}

func (f *fakeAPI) VarsCached(_ context.Context, id, match string) (pvs.Vars, error) {
	if id != varsCacheID || match != "/" {
		return nil, errors.New("unexpected cache query")
	}
	return f.vars, f.errs[EndpointVars]
}

func (f *fakeAPI) CommInterfaces(context.Context) (*pvs.CommInterfaces, error) {
	return f.comm, f.errs[EndpointCommInterfaces]
}

// fixtureSet names the testdata files for one device capture.
type fixtureSet struct{ devices, vars, comm string }

var (
	// nightFixtures is synthetic, built to cover edge cases (asleep, stale,
	// unknown fields, cell uplink up).
	nightFixtures = fixtureSet{"devices_list.json", "vars.json", "communication_interfaces.json"}
	// dayFixtures is a sanitized real capture from a 16-inverter PVS6 at
	// midday (Dec 2026, firmware 2025.10).
	dayFixtures = fixtureSet{"devices_list_day.json", "vars_day.json", "communication_interfaces.json"}
)

func loadFixtures(t *testing.T) *fakeAPI {
	t.Helper()
	return loadFixtureSet(t, nightFixtures)
}

func loadFixtureSet(t *testing.T, fs fixtureSet) *fakeAPI {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile("../../testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	dl, err := pvs.ParseDeviceList(read(fs.devices))
	if err != nil {
		t.Fatal(err)
	}
	v, err := pvs.ParseVars(read(fs.vars))
	if err != nil {
		t.Fatal(err)
	}
	ci, err := pvs.ParseCommInterfaces(read(fs.comm))
	if err != nil {
		t.Fatal(err)
	}
	return &fakeAPI{devices: dl, vars: v, comm: ci, errs: map[string]error{}}
}

// newTestPoller builds a poller whose clock is controlled by *now.
func newTestPoller(api API, now *time.Time) *Poller {
	p := NewPoller(api, 30*time.Second, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.now = func() time.Time { return *now }
	return p
}

func newTestCollector(p *Poller, now *time.Time, opts Options) *Collector {
	c := New(p, opts)
	c.now = func() time.Time { return *now }
	return c
}

// scrape renders the collector's output in the text exposition format.
func scrape(t *testing.T, c prometheus.Collector) string {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var buf bytes.Buffer
	enc := expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, mf := range mfs {
		if err := enc.Encode(mf); err != nil {
			t.Fatal(err)
		}
	}
	return buf.String()
}

func TestGolden(t *testing.T) {
	tests := []struct {
		name     string
		fixtures fixtureSet
		golden   string
	}{
		{"night synthetic", nightFixtures, "testdata/fixtures.prom"},
		{"day capture", dayFixtures, "testdata/fixtures_day.prom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := fixedNow
			p := newTestPoller(loadFixtureSet(t, tt.fixtures), &now)
			p.RecordLogin(nil)
			p.PollOnce(context.Background())
			got := scrape(t, newTestCollector(p, &now, Options{MaxStaleness: 90 * time.Second, UnmappedFields: true}))

			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(tt.golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(tt.golden)
			if err != nil {
				t.Fatalf("%v (run go test -update to create)", err)
			}
			if got != string(want) {
				t.Errorf("output differs from %s (run go test ./internal/collector -update and review the diff)\n%s", tt.golden, firstDiff(string(want), got))
			}
		})
	}
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return "line " + strconv.Itoa(i+1) + ":\n  want: " + x + "\n  got:  " + y
		}
	}
	return ""
}

// Selected values that encode unit conversions and semantics, checked
// explicitly so a golden-file regeneration cannot silently bless a mistake.
func TestKeyValues(t *testing.T) {
	now := fixedNow
	p := newTestPoller(loadFixtures(t), &now)
	p.PollOnce(context.Background())
	out := scrape(t, newTestCollector(p, &now, Options{MaxStaleness: 90 * time.Second, UnmappedFields: true}))

	tests := []struct {
		name string
		line string
	}{
		{"inverter kW to W", `sunpower_pvs_inverter_ac_power_watts{device_id="E00000000000001"} 267.4`},
		{"inverter DC power from p_mppt1_kw", `sunpower_pvs_inverter_dc_power_watts{device_id="E00000000000001"} 277.9`},
		{"non-working inverter keeps lifetime energy", `sunpower_pvs_inverter_energy_total_watt_hours{device_id="E00000000000003"} 2.7015e+06`},
		{"non-working inverter keeps data age", `sunpower_pvs_device_data_age_seconds{device_id="E00000000000003",device_type="Inverter"} 21600`},
		{"inverter lifetime kWh to Wh", `sunpower_pvs_inverter_energy_total_watt_hours{device_id="E00000000000001"} 2.8123057e+06`},
		{"stale inverter age", `sunpower_pvs_device_data_age_seconds{device_id="E00000000000003",device_type="Inverter"} 21600`},
		{"meter mode label", `sunpower_pvs_power_meter_average_real_power_watts{device_id="PVS6M00000000c",mode="consumption"} -1250`},
		{"meter leg", `sunpower_pvs_power_meter_leg_voltage_volts{device_id="PVS6M00000000c",leg="2",mode="consumption"} 122.0454`},
		{"supervisor KiB to bytes", `sunpower_pvs_supervisor_mem_used_bytes{device_id="ZT000000000000000001"} 7.5534336e+07`},
		{"percent to ratio", `sunpower_pvs_system_flash_usage_ratio 0.73`},
		{"hex var", `sunpower_pvs_system_flash_wear_type_b 2`},
		{"clock offset", `sunpower_pvs_clock_offset_seconds -30`},
		{"device counts", `sunpower_pvs_devices{device_type="Inverter",state="error"} 2`},
		{"unmapped device field", `sunpower_pvs_device_field_value{device_id="E00000000000003",device_type="Inverter",field="new_field_x"} 7.5`},
		{"unmapped var", `sunpower_pvs_var_value{name="/network/report/send"} 0`},
		{"cell internet up", `sunpower_pvs_communication_interface_internet_up{interface="cell"} 1`},
		{"system internet up", `sunpower_pvs_communication_interface_internet_up{interface="system"} 1`},
		{"comm bool field", `sunpower_pvs_communication_interface_value{field="is_primary",interface="cell"} 1`},
		{"livedata all-zero is flagged", `sunpower_pvs_site_livedata_available 0`},
		{"up", `sunpower_pvs_up 1`},
	}
	for _, tt := range tests {
		if !strings.Contains(out, "\n"+tt.line+"\n") {
			t.Errorf("%s: missing line %q", tt.name, tt.line)
		}
	}

	absent := []struct {
		name, substr string
	}{
		{"asleep inverter has no power sample", `inverter_ac_power_watts{device_id="E00000000000002"}`},
		{"asleep inverter has no data age", `device_data_age_seconds{device_id="E00000000000002"`},
		// E3 is in error but devices/list still carries its last readings.
		{"stale inverter: no repeated power", `inverter_ac_power_watts{device_id="E00000000000003"}`},
		{"stale inverter: no repeated DC power", `inverter_dc_power_watts{device_id="E00000000000003"}`},
		{"stale inverter: no repeated status", `inverter_status_indicator{device_id="E00000000000003"}`},
		{"stale inverter: suppressed fields not unmapped", `field="p_3phsum_kw"`},
		{"zero livedata not exported as values", `sunpower_pvs_site_pv_power_watts`},
		{"meter vars are not duplicated", `/sys/devices/meter/`},
		{"identity fields not exported as values", `field="slave"`},
	}
	for _, tt := range absent {
		if strings.Contains(out, tt.substr) {
			t.Errorf("%s: output unexpectedly contains %q", tt.name, tt.substr)
		}
	}
}

// TestDayCapture checks invariants on the real midday capture.
func TestDayCapture(t *testing.T) {
	now := fixedNow
	api := loadFixtureSet(t, dayFixtures)
	p := newTestPoller(api, &now)
	p.PollOnce(context.Background())
	c := newTestCollector(p, &now, Options{UnmappedFields: true})
	out := scrape(t, c)

	// Every inverter is awake and maps fully onto dedicated metrics.
	if got := gaugeValue(t, c, "sunpower_pvs_devices", map[string]string{"device_type": "Inverter", "state": "working"}); got != 16 {
		t.Errorf("working inverters = %v, want 16", got)
	}
	for _, bad := range []string{
		`device_type="Inverter",field=`, // no unmapped inverter fields
		`/sys/devices/inverter/`,        // per-inverter vars are not duplicated
		`/sys/devices/meter/`,
	} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q", bad)
		}
	}

	// Unit scaling: inverter AC output sums to roughly the production meter.
	var sum, meter float64
	for _, d := range api.devices.Devices {
		v, _ := d.Float("p_3phsum_kw")
		switch {
		case d.Type() == pvs.DeviceTypeInverter:
			sum += gaugeValue(t, c, "sunpower_pvs_inverter_ac_power_watts", map[string]string{"device_id": d.Serial()})
		case d.Type() == pvs.DeviceTypeMeter && d.MeterMode() == "production":
			meter = gaugeValue(t, c, "sunpower_pvs_power_meter_average_real_power_watts", map[string]string{"device_id": d.Serial()})
			if meter != scaled(v, kilo) {
				t.Errorf("meter power %v != %v", meter, scaled(v, kilo))
			}
		}
	}
	if meter < 1000 || sum < 0.95*meter || sum > 1.05*meter {
		t.Errorf("sum of inverter AC power %.0f W vs production meter %.0f W: want within 5%%", sum, meter)
	}
}

func TestEmitFieldSpecs(t *testing.T) {
	fam := newFamily("test_watts", "test", gauge, "device_id")
	cum := newFamily("test_total", "test", gauge, "device_id")
	specs := []fieldSpec{
		{fam: fam, fields: []string{"new", "old"}, scale: kilo},
		{fam: cum, fields: []string{"lifetime"}, cumulative: true},
	}
	tests := []struct {
		name           string
		fields         map[string]string
		cumulativeOnly bool
		want           map[string]float64 // metric name -> value
	}{
		{"first alternative wins", map[string]string{"new": "0.5", "old": "0.9"}, false, map[string]float64{"test_watts": 500}},
		{"falls back to second", map[string]string{"old": "0.9"}, false, map[string]float64{"test_watts": 900}},
		{"non-numeric skipped", map[string]string{"new": "N/A", "old": "0.25"}, false, map[string]float64{"test_watts": 250}},
		{"absent emits nothing", map[string]string{}, false, map[string]float64{}},
		{"cumulative only", map[string]string{"new": "0.5", "lifetime": "12"}, true, map[string]float64{"test_total": 12}},
		{"both", map[string]string{"new": "0.5", "lifetime": "12"}, false, map[string]float64{"test_watts": 500, "test_total": 12}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := make(chan prometheus.Metric, 10)
			used := emitFieldSpecs(ch, pvs.Device{Fields: tt.fields}, specs, []string{"X"}, tt.cumulativeOnly, nil)
			close(ch)
			got := map[string]float64{}
			for m := range ch {
				var pb dto.Metric
				if err := m.Write(&pb); err != nil {
					t.Fatal(err)
				}
				name := strings.TrimPrefix(m.Desc().String(), `Desc{fqName: "`+Namespace+"_")
				name = name[:strings.IndexByte(name, '"')]
				got[name] = pb.GetGauge().GetValue()
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("emitted %v, want %v", got, tt.want)
			}
			for _, f := range []string{"new", "old", "lifetime"} {
				if !used[f] {
					t.Errorf("field %q not reported as used", f)
				}
			}
		})
	}
}

// TestInverterEnergyRegression replays the lifetime-energy readings observed
// when an inverter was unplugged and reconnected: its counter came back 6.3 Wh
// lower, which Prometheus would read as a reset.
func TestInverterEnergyRegression(t *testing.T) {
	now := fixedNow
	api := loadFixtures(t)
	p := newTestPoller(api, &now)
	c := newTestCollector(p, &now, Options{})

	steps := []struct {
		kwh  string  // ltea_3phsum_kwh reported for E00000000000001
		want float64 // exported watt-hours
	}{
		{"2667.0150", 2667015.0},
		{"2667.0087", 2667015.0}, // regressed after reconnect: held
		{"2667.0124", 2667015.0}, // still below the high-water mark
		{"2667.0164", 2667016.4}, // caught up: live again
		{"5.0000", 5000},         // large drop: a genuine reset, passed through
		{"5.0100", 5010},
	}
	for i, st := range steps {
		api.devices.Devices[3].Fields["ltea_3phsum_kwh"] = st.kwh
		p.PollOnce(context.Background())
		got := gaugeValue(t, c, "sunpower_pvs_inverter_energy_total_watt_hours", map[string]string{"device_id": "E00000000000001"})
		if got != st.want {
			t.Errorf("step %d (%s kWh): exported %v, want %v", i, st.kwh, got, st.want)
		}
	}
}

func TestMonotonic(t *testing.T) {
	tests := []struct {
		name string
		in   []float64
		want []float64
	}{
		{"increasing", []float64{1, 2, 3}, []float64{1, 2, 3}},
		{"small dip held", []float64{100, 94, 99, 101}, []float64{100, 100, 100, 101}},
		{"dip at threshold held", []float64{2000, 1000}, []float64{2000, 2000}},
		{"large drop passes", []float64{5000, 3999, 4000}, []float64{5000, 3999, 4000}},
		{"flat", []float64{7, 7}, []float64{7, 7}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMonotonic()
			for i, v := range tt.in {
				if got := m.apply("k", v); got != tt.want[i] {
					t.Errorf("apply #%d(%v) = %v, want %v", i, v, got, tt.want[i])
				}
			}
			if got := m.apply("other", 1); got != 1 {
				t.Errorf("keys not independent: %v", got)
			}
		})
	}
}

func TestSecretsNeverExported(t *testing.T) {
	for _, fs := range []fixtureSet{nightFixtures, dayFixtures} {
		now := fixedNow
		p := newTestPoller(loadFixtureSet(t, fs), &now)
		p.PollOnce(context.Background())
		out := scrape(t, newTestCollector(p, &now, Options{UnmappedFields: true}))
		for _, secret := range []string{"DEADBEEF", "SunPower00000", "SomeHomeWifi", "wpa_key", "ssid"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s: output contains %q", fs.devices, secret)
			}
		}
	}
}

func TestUnmappedFieldsOption(t *testing.T) {
	tests := []struct {
		enabled bool
		want    bool
	}{{true, true}, {false, false}}
	for _, tt := range tests {
		now := fixedNow
		p := newTestPoller(loadFixtures(t), &now)
		p.PollOnce(context.Background())
		out := scrape(t, newTestCollector(p, &now, Options{UnmappedFields: tt.enabled}))
		for _, name := range []string{"sunpower_pvs_device_field_value", "sunpower_pvs_var_value"} {
			if got := strings.Contains(out, name+"{"); got != tt.want {
				t.Errorf("UnmappedFields=%v: %s present = %v, want %v", tt.enabled, name, got, tt.want)
			}
		}
	}
}

func TestStaleness(t *testing.T) {
	tests := []struct {
		name         string
		maxStaleness time.Duration
		elapsed      time.Duration // time since the successful poll
		wantData     bool
	}{
		{"fresh", 90 * time.Second, 10 * time.Second, true},
		{"at limit", 90 * time.Second, 90 * time.Second, true},
		{"past limit", 90 * time.Second, 91 * time.Second, false},
		{"no limit", 0, 24 * time.Hour, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := fixedNow
			p := newTestPoller(loadFixtures(t), &now)
			p.PollOnce(context.Background())
			now = now.Add(tt.elapsed)
			out := scrape(t, newTestCollector(p, &now, Options{MaxStaleness: tt.maxStaleness}))
			for _, name := range []string{"sunpower_pvs_device_info", "sunpower_pvs_system_info", "sunpower_pvs_communication_interface_info"} {
				if got := strings.Contains(out, name+"{"); got != tt.wantData {
					t.Errorf("%s present = %v, want %v", name, got, tt.wantData)
				}
			}
			// Self-metrics are always exported.
			if !strings.Contains(out, "sunpower_pvs_up ") {
				t.Error("sunpower_pvs_up missing")
			}
		})
	}
}

func TestPollFailures(t *testing.T) {
	tests := []struct {
		name       string
		failing    []string
		wantUp     float64
		wantErrors map[string]float64
	}{
		{"all ok", nil, 1, map[string]float64{EndpointDeviceList: 0, EndpointVars: 0, EndpointCommInterfaces: 0}},
		{"devices fail", []string{EndpointDeviceList}, 0, map[string]float64{EndpointDeviceList: 1, EndpointVars: 0, EndpointCommInterfaces: 0}},
		{"vars fail only", []string{EndpointVars}, 1, map[string]float64{EndpointDeviceList: 0, EndpointVars: 1, EndpointCommInterfaces: 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := fixedNow
			api := loadFixtures(t)
			p := newTestPoller(api, &now)
			p.PollOnce(context.Background()) // first poll succeeds
			for _, ep := range tt.failing {
				api.errs[ep] = errors.New("boom")
			}
			p.PollOnce(context.Background())
			c := newTestCollector(p, &now, Options{MaxStaleness: time.Hour})

			if got := gaugeValue(t, c, "sunpower_pvs_up", nil); got != tt.wantUp {
				t.Errorf("up = %v, want %v", got, tt.wantUp)
			}
			for ep, want := range tt.wantErrors {
				if got := gaugeValue(t, c, "sunpower_pvs_poll_errors_total", map[string]string{"endpoint": ep}); got != want {
					t.Errorf("poll_errors_total{%s} = %v, want %v", ep, got, want)
				}
			}
			// The last good device data is still served within MaxStaleness.
			if !strings.Contains(scrape(t, c), "sunpower_pvs_device_info{") {
				t.Error("last good device data not exported")
			}
		})
	}
}

func TestDeviceDisappears(t *testing.T) {
	now := fixedNow
	api := loadFixtures(t)
	p := newTestPoller(api, &now)
	p.PollOnce(context.Background())

	full := api.devices
	var fewer []pvs.Device
	for _, d := range full.Devices {
		if d.Serial() != "E00000000000001" {
			fewer = append(fewer, d)
		}
	}
	api.devices = &pvs.DeviceList{Result: "succeed", Devices: fewer}
	p.PollOnce(context.Background())
	c := newTestCollector(p, &now, Options{})

	tests := []struct {
		id   string
		want float64
	}{
		{"E00000000000001", 0}, // vanished
		{"E00000000000002", 1},
		{"ZT000000000000000001", 1},
	}
	for _, tt := range tests {
		got := gaugeValue(t, c, "sunpower_pvs_device_present", map[string]string{"device_id": tt.id})
		if got != tt.want {
			t.Errorf("device_present{%s} = %v, want %v", tt.id, got, tt.want)
		}
	}
	if strings.Contains(scrape(t, c), `inverter_ac_power_watts{device_id="E00000000000001"}`) {
		t.Error("vanished inverter still has power samples")
	}
}

func TestLivedataExportedWhenPopulated(t *testing.T) {
	now := fixedNow
	api := loadFixtures(t)
	api.vars["/sys/livedata/time"] = "1782072000"
	api.vars["/sys/livedata/pv_p"] = "4.2"
	api.vars["/sys/livedata/net_p"] = "-1.5"
	p := newTestPoller(api, &now)
	p.PollOnce(context.Background())
	c := newTestCollector(p, &now, Options{})

	tests := []struct {
		name string
		want float64
	}{
		{"sunpower_pvs_site_livedata_available", 1},
		{"sunpower_pvs_site_pv_power_watts", 4200},
		{"sunpower_pvs_site_net_power_watts", -1500},
	}
	for _, tt := range tests {
		if got := gaugeValue(t, c, tt.name, nil); got != tt.want {
			t.Errorf("%s = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestLoginCounters(t *testing.T) {
	now := fixedNow
	p := newTestPoller(loadFixtures(t), &now)
	for _, err := range []error{nil, errors.New("401"), nil, nil} {
		p.RecordLogin(err)
	}
	c := newTestCollector(p, &now, Options{})
	tests := []struct {
		result string
		want   float64
	}{{"success", 3}, {"failure", 1}}
	for _, tt := range tests {
		if got := gaugeValue(t, c, "sunpower_pvs_logins_total", map[string]string{"result": tt.result}); got != tt.want {
			t.Errorf("logins_total{%s} = %v, want %v", tt.result, got, tt.want)
		}
	}
}

// gaugeValue returns the value of the single series of name matching labels
// (a subset match). It fails the test if there is not exactly one.
func gaugeValue(t *testing.T, c prometheus.Collector, name string, labels map[string]string) float64 {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(c)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var found []float64
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	metric:
		for _, m := range mf.GetMetric() {
			have := map[string]string{}
			for _, lp := range m.GetLabel() {
				have[lp.GetName()] = lp.GetValue()
			}
			for k, v := range labels {
				if have[k] != v {
					continue metric
				}
			}
			switch {
			case m.Gauge != nil:
				found = append(found, m.GetGauge().GetValue())
			case m.Counter != nil:
				found = append(found, m.GetCounter().GetValue())
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s%v: found %d series, want 1", name, labels, len(found))
	}
	return found[0]
}
