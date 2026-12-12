package collector

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
)

// Namespace prefixes every metric. It matches the SunPower-era
// sunpower-pvs-exporter so existing dashboards keep working.
const Namespace = "sunpower_pvs"

// family is one metric name with its fixed variable labels.
type family struct {
	desc *prometheus.Desc
	typ  prometheus.ValueType
}

func newFamily(name, help string, typ prometheus.ValueType, labels ...string) *family {
	return &family{desc: prometheus.NewDesc(Namespace+"_"+name, help, labels, nil), typ: typ}
}

// fieldSpec maps a device/var field onto a family.
type fieldSpec struct {
	fam *family
	// fields are alternative source keys; the first one present is used
	// (firmware generations differ, e.g. p_mpptsum_kw vs p_mppt1_kw).
	fields []string
	// scale multiplies the raw value (e.g. 1000 for kW -> W). 0 means 1.
	scale float64
	// extra are label values appended after the per-device labels (e.g. leg).
	extra []string
	// cumulative marks lifetime totals, which stay correct when the device
	// stops reporting; instantaneous readings do not (see emitFieldSpecs).
	cumulative bool
}

// scaled multiplies a raw device value by a unit factor (0 means 1). The
// result is rounded to 12 significant digits so that, e.g., 0.2674 kW is
// exported as 267.4 W rather than 267.40000000000003; device values carry far
// less precision than that.
func scaled(v, factor float64) float64 {
	if factor == 0 || factor == 1 {
		return v
	}
	r, err := strconv.ParseFloat(strconv.FormatFloat(v*factor, 'g', 12, 64), 64)
	if err != nil {
		return v * factor
	}
	return r
}

const (
	kilo = 1000
	kibi = 1024
	pct  = 0.01
)

var (
	gauge   = prometheus.GaugeValue
	counter = prometheus.CounterValue
)

// --- Inverters (per microinverter / AC module). Labels: device_id.
var inverterSpecs = func() []fieldSpec {
	f := func(name, help string, typ prometheus.ValueType) *family {
		return newFamily("inverter_"+name, help, typ, "device_id")
	}
	return []fieldSpec{
		{fam: f("ac_power_watts", "Inverter AC output power.", gauge), fields: []string{"p_3phsum_kw"}, scale: kilo},
		{fam: f("ac_current_amperes", "Inverter AC output current.", gauge), fields: []string{"i_3phsum_a"}},
		{fam: f("ac_voltage_volts", "Inverter AC voltage (line-to-neutral average).", gauge), fields: []string{"vln_3phavg_v"}},
		{fam: f("dc_power_watts", "Inverter DC (panel/MPPT) input power.", gauge), fields: []string{"p_mpptsum_kw", "p_mppt1_kw"}, scale: kilo},
		{fam: f("dc_current_amperes", "Inverter DC (panel/MPPT) input current.", gauge), fields: []string{"i_mppt1_a"}},
		{fam: f("dc_voltage_volts", "Inverter DC (panel/MPPT) input voltage.", gauge), fields: []string{"v_mppt1_v"}},
		{fam: f("operating_frequency_hertz", "Inverter AC operating frequency.", gauge), fields: []string{"freq_hz"}},
		{fam: f("energy_total_watt_hours", "Inverter lifetime energy produced.", gauge), fields: []string{"ltea_3phsum_kwh"}, scale: kilo, cumulative: true},
		{fam: f("heatsink_temperature_celsius", "Inverter heatsink temperature.", gauge), fields: []string{"t_htsnk_degc"}},
		{fam: f("status_indicator", "Inverter stat_ind status code as reported (0 is normal).", gauge), fields: []string{"stat_ind"}},
	}
}()

// --- Power meters. Labels: device_id, mode (production|consumption).
var meterSpecs = func() []fieldSpec {
	f := func(name, help string, extra ...string) *family {
		return newFamily("power_meter_"+name, help, gauge, append([]string{"device_id", "mode"}, extra...)...)
	}
	legP := f("leg_real_power_watts", "Per-leg real power (split-phase).", "leg")
	legI := f("leg_current_amperes", "Per-leg current (split-phase).", "leg")
	legV := f("leg_voltage_volts", "Per-leg line-to-neutral voltage (split-phase).", "leg")
	return []fieldSpec{
		{fam: f("average_real_power_watts", "Average real power (positive = flowing in the measured direction)."), fields: []string{"p_3phsum_kw"}, scale: kilo},
		{fam: f("average_reactive_power_volt_amperes_reactive", "Average reactive power."), fields: []string{"q_3phsum_kvar"}, scale: kilo},
		{fam: f("average_apparent_power_volt_amperes", "Average apparent power."), fields: []string{"s_3phsum_kva"}, scale: kilo},
		{fam: f("power_factor_real_power_per_apparent_power", "Power factor (real / apparent power) ratio."), fields: []string{"tot_pf_rto"}},
		{fam: f("ac_frequency_hertz", "AC line frequency."), fields: []string{"freq_hz"}},
		{fam: f("net_energy_watt_hours", "Lifetime net energy (can decrease)."), fields: []string{"net_ltea_3phsum_kwh"}, scale: kilo},
		{fam: f("positive_energy_watt_hours", "Lifetime energy in the positive direction."), fields: []string{"pos_ltea_3phsum_kwh"}, scale: kilo},
		{fam: f("negative_energy_watt_hours", "Lifetime energy in the negative direction."), fields: []string{"neg_ltea_3phsum_kwh"}, scale: kilo},
		{fam: f("ct_rated_current_amperes", "Current transformer rating (CT scale factor)."), fields: []string{"ct_scl_fctr"}},
		{fam: f("current_amperes", "Current."), fields: []string{"i_a"}},
		{fam: f("voltage_volts", "Line-to-line (L1-L2) voltage."), fields: []string{"v12_v"}},
		{fam: legP, fields: []string{"p1_kw"}, scale: kilo, extra: []string{"1"}},
		{fam: legP, fields: []string{"p2_kw"}, scale: kilo, extra: []string{"2"}},
		{fam: legI, fields: []string{"i1_a"}, extra: []string{"1"}},
		{fam: legI, fields: []string{"i2_a"}, extra: []string{"2"}},
		{fam: legV, fields: []string{"v1n_v"}, extra: []string{"1"}},
		{fam: legV, fields: []string{"v2n_v"}, extra: []string{"2"}},
	}
}()

// --- Supervisor (the PVS itself, from devices/list). Labels: device_id.
// Note: on 2025.10 firmware these dl_* values appear to refresh rarely; check
// sunpower_pvs_device_data_age_seconds before trusting them.
var supervisorSpecs = func() []fieldSpec {
	f := func(name, help string, typ prometheus.ValueType) *family {
		return newFamily("supervisor_"+name, help, typ, "device_id")
	}
	return []fieldSpec{
		{fam: f("communication_errors_total", "Data-logger communication errors since boot.", counter), fields: []string{"dl_comm_err"}},
		{fam: f("errors_total", "Data-logger errors since boot.", counter), fields: []string{"dl_err_count"}},
		{fam: f("skipped_scans_total", "Data-logger skipped scans since boot.", counter), fields: []string{"dl_skipped_scans"}},
		{fam: f("untransmitted_events_total", "Data-logger events not yet transmitted upstream.", counter), fields: []string{"dl_untransmitted"}},
		{fam: f("uptime_seconds_total", "Data-logger uptime.", counter), fields: []string{"dl_uptime"}},
		{fam: f("cpu_loadavg", "CPU load average.", gauge), fields: []string{"dl_cpu_load"}},
		{fam: f("mem_used_bytes", "Memory used.", gauge), fields: []string{"dl_mem_used"}, scale: kibi},
		{fam: f("flash_storage_available_bytes", "Flash storage available.", gauge), fields: []string{"dl_flash_avail"}, scale: kibi},
		{fam: f("scan_time_seconds", "Data-logger scan interval.", gauge), fields: []string{"dl_scan_time"}},
	}
}()

// deviceIdentityFields are devices/list fields that describe a device rather
// than measure it; they are never exported as values.
var deviceIdentityFields = map[string]bool{
	"SERIAL": true, "DEVICE_TYPE": true, "TYPE": true, "MODEL": true, "DESCR": true,
	"STATE": true, "STATEDESCR": true, "DETAIL": true, "ISDETAIL": true,
	"SWVER": true, "HWVER": true, "hw_version": true, "MOD_SN": true, "module_serial": true,
	"NMPLT_SKU": true, "module_sku": true, "PANEL": true, "PORT": true, "interface": true,
	"slave": true, "panid": true, "origin": true, "OPERATION": true,
	"DATATIME": true, "CURTIME": true,
}

// --- Device-generic metrics.
var (
	descDeviceInfo = prometheus.NewDesc(Namespace+"_device_info",
		"Device identity; always 1.",
		[]string{"device_id", "device_type", "type", "model", "description", "software_version",
			"hardware_version", "module_serial", "module_sku", "panel", "interface", "mode"}, nil)
	// Same labels as the SunPower-era exporter, for dashboard compatibility.
	descDeviceState = prometheus.NewDesc(Namespace+"_device_state",
		"1 if the device's STATE is \"working\", else 0.",
		[]string{"device_id", "device_type", "model", "state", "software_version", "type"}, nil)
	descDeviceDataAge = prometheus.NewDesc(Namespace+"_device_data_age_seconds",
		"Age of the device's last data sample (CURTIME - DATATIME, both device clock, so independent of clock error).",
		[]string{"device_id", "device_type"}, nil)
	descDevicePresent = prometheus.NewDesc(Namespace+"_device_present",
		"1 if the device is in the latest devices/list, 0 if it was seen earlier in this exporter's lifetime but has disappeared.",
		[]string{"device_id", "device_type"}, nil)
	descDevices = prometheus.NewDesc(Namespace+"_devices",
		"Number of devices in devices/list by type and state.",
		[]string{"device_type", "state"}, nil)
	descDeviceField = prometheus.NewDesc(Namespace+"_device_field_value",
		"Numeric devices/list field without a dedicated metric (raw value, unconverted).",
		[]string{"device_id", "device_type", "field"}, nil)
	descClockOffset = prometheus.NewDesc(Namespace+"_clock_offset_seconds",
		"PVS clock minus exporter host clock, from the newest CURTIME in devices/list (1 s resolution).",
		nil, nil)
)

// --- VarServer system metrics. Labels: none.
var varSpecs = func() []varSpec {
	f := func(name, help string) *family { return newFamily(name, help, gauge) }
	return []varSpec{
		{"/sys/info/uptime", f("system_uptime_seconds", "PVS operating-system uptime."), 1},
		{"/sys/info/cpu_usage", f("system_cpu_usage_ratio", "PVS CPU usage."), pct},
		{"/sys/info/ram_usage", f("system_memory_usage_ratio", "PVS RAM usage."), pct},
		{"/sys/info/flash_usage", f("system_flash_usage_ratio", "PVS flash usage."), pct},
		{"/sys/toggle_cell/cell_connected", f("system_cell_connected", "1 if the cellular modem reports a connection."), 1},
		{"/sys/toggle_cell/broadband_connected", f("system_broadband_connected", "1 if wired/Wi-Fi broadband reports a connection."), 1},
		{"/sys/toggle_cell/low_data_mode", f("system_cell_low_data_mode", "Cellular low-data mode flag."), 1},
		{"/sys/telemetryws/enable", f("system_telemetry_websocket_enabled", "1 if the port-9002 telemetry WebSocket is enabled."), 1},
		{"/sys/pvs/usb_erase_count", f("system_usb_erase_count", "USB storage erase count."), 1},
		{"/sys/pvs/flashwear_type_b", f("system_flash_wear_type_b", "Flash wear indicator (eMMC type-B life estimate code)."), 1},
	}
}()

// varSpec maps one VarServer var onto an unlabelled gauge.
type varSpec struct {
	name  string
	fam   *family
	scale float64
}

// Site aggregate (/sys/livedata). Exported only while livedata is populated
// (time != 0); on some units it stays all-zero.
var livedataSpecs = func() []varSpec {
	f := func(name, help string) *family { return newFamily("site_"+name, help, gauge) }
	return []varSpec{
		{"/sys/livedata/pv_p", f("pv_power_watts", "Site PV production power."), kilo},
		{"/sys/livedata/pv_en", f("pv_energy_watt_hours", "Site PV lifetime energy."), kilo},
		{"/sys/livedata/net_p", f("net_power_watts", "Site net grid power (positive = importing)."), kilo},
		{"/sys/livedata/net_en", f("net_energy_watt_hours", "Site net grid lifetime energy."), kilo},
		{"/sys/livedata/site_load_p", f("load_power_watts", "Site load power."), kilo},
		{"/sys/livedata/site_load_en", f("load_energy_watt_hours", "Site load lifetime energy."), kilo},
		{"/sys/livedata/ess_p", f("storage_power_watts", "Energy-storage power."), kilo},
		{"/sys/livedata/ess_en", f("storage_energy_watt_hours", "Energy-storage lifetime energy."), kilo},
		{"/sys/livedata/soc", f("storage_state_of_charge", "Energy-storage state of charge, as reported."), 1},
		{"/sys/livedata/backupTimeRemaining", f("backup_time_remaining", "Backup time remaining, as reported."), 1},
		{"/sys/livedata/midstate", f("mid_state", "Microgrid interconnect device state code."), 1},
	}
}()

const livedataTimeVar = "/sys/livedata/time"

var (
	descLivedataAvailable = prometheus.NewDesc(Namespace+"_site_livedata_available",
		"1 if /sys/livedata is populated (time != 0).", nil, nil)
	descSystemInfo = prometheus.NewDesc(Namespace+"_system_info",
		"PVS system identity from VarServer /sys/info; always 1.",
		[]string{"serial", "model", "hardware_revision", "software_revision", "firmware_revision",
			"board_type", "system_type", "finance_type", "lan_mac", "active_interface"}, nil)
	descNetIfState = prometheus.NewDesc(Namespace+"_network_interface_state",
		"VarServer /net/<interface>/state; 1 for the reported state.",
		[]string{"interface", "state"}, nil)
	descVarValue = prometheus.NewDesc(Namespace+"_var_value",
		"Numeric VarServer variable without a dedicated metric (raw value).",
		[]string{"name"}, nil)
)

// systemInfoLabels maps descSystemInfo labels to /sys/info vars, in order.
var systemInfoLabels = []string{
	"/sys/info/serialnum", "/sys/info/model", "/sys/info/hwrev", "/sys/info/sw_rev", "/sys/info/fwrev",
	"/sys/info/boardtype", "/sys/info/sys_type", "/sys/info/finance_type", "/sys/info/lmac", "/sys/info/active_interface",
}

// --- communication/interfaces.
var (
	commInfoLabels = []string{"interface", "internet", "sms", "state", "link", "status", "mode", "pairing", "modem", "sim", "provider"}
	descCommInfo   = prometheus.NewDesc(Namespace+"_communication_interface_info",
		"Communication interface status (communication/interfaces); always 1.", commInfoLabels, nil)
	descCommInternet = prometheus.NewDesc(Namespace+"_communication_interface_internet_up",
		"1 if the interface reports internet reachability (interface=\"system\" is the overall status).",
		[]string{"interface"}, nil)
	descCommValue = prometheus.NewDesc(Namespace+"_communication_interface_value",
		"Numeric communication-interface field (e.g. cell signal, PLC speed).",
		[]string{"interface", "field"}, nil)
)

// --- Exporter self-metrics.
var (
	descUp = prometheus.NewDesc(Namespace+"_up",
		"1 if the last devices/list poll succeeded.", nil, nil)
	descPollSuccess = prometheus.NewDesc(Namespace+"_poll_success",
		"1 if the last poll of the endpoint succeeded.", []string{"endpoint"}, nil)
	descPollDuration = prometheus.NewDesc(Namespace+"_poll_duration_seconds",
		"Duration of the last poll of the endpoint.", []string{"endpoint"}, nil)
	descPollErrors = prometheus.NewDesc(Namespace+"_poll_errors_total",
		"Failed polls of the endpoint.", []string{"endpoint"}, nil)
	descLastSuccess = prometheus.NewDesc(Namespace+"_last_poll_success_timestamp_seconds",
		"Exporter-host Unix time of the last successful poll of the endpoint.", []string{"endpoint"}, nil)
	descLogins = prometheus.NewDesc(Namespace+"_logins_total",
		"Login attempts to the PVS by result.", []string{"result"}, nil)
	descInterval = prometheus.NewDesc(Namespace+"_poll_interval_seconds",
		"Configured poll interval.", nil, nil)
)

// sensitiveVar reports whether a VarServer var must never be exported, even as
// a label (Wi-Fi credentials are readable pre-auth on this firmware).
func sensitiveVar(name string) bool {
	switch name {
	case "/sys/info/ssid", "/sys/info/wpa_key":
		return true
	}
	for _, s := range []string{"key", "pass", "secret", "token", "psk"} {
		if containsFold(name, s) {
			return true
		}
	}
	return false
}
