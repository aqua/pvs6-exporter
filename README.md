# pvs6-exporter

A Prometheus exporter for **SunPower PVS6** supervisors running the
post-acquisition **SunStrong** firmware (2025.06 and later, which put the local
API behind authentication). It reports per-microinverter, per-meter and
system-level metrics, so you can watch production and spot a failed inverter or
underperforming panel, with no SunPower or SunStrong cloud involved.

It is written for operators who keep the PVS6 **off the Internet**. With no
vendor security support and no time sync, the device's clock is not trusted
(see [Clock handling](#clock-handling)).

- Polls the PVS6 on its own schedule (`-pvs-poll-interval`), so Prometheus
  scrapes never reach the device.
- Logs in with the owner credential derived from the serial number, and logs in
  again when the session expires.
- Fetches the serial number from the device (and caches it) if you don't supply
  it.
- Keeps the SunPower-era metric names of
  [sunpower-pvs-exporter](https://github.com/ginoledesma/sunpower-pvs-exporter),
  so existing dashboards keep working.

The device protocol is documented in [docs/PVS6-API.md](docs/PVS6-API.md).

## Quick start

```sh
go build ./cmd/pvs6-exporter
./pvs6-exporter -pvs-url https://172.27.153.1
curl -s localhost:9110/metrics | grep sunpower_pvs_inverter_ac_power_watts
```

Connect the exporter host to the PVS6's **LAN/installer** Ethernet port and give
the host a static address in `172.27.153.0/24`. The PVS6 does not serve DHCP on
that port. See [docs/PVS6-API.md §2](docs/PVS6-API.md#2-physical--network-setup).

## Configuration

Every flag also reads an environment variable, which the flag overrides. An
empty variable counts as unset.

| Flag | Env (`PVS6_EXPORTER_…`) | Default | Meaning |
|---|---|---|---|
| `-web-listen-address` | `LISTEN_ADDRESS` | `:9110` | Where to serve `/metrics` |
| `-pvs-url` | `PVS_URL` | `https://172.27.153.1` | PVS6 base URL (http also works) |
| `-pvs-serial` | `SERIAL` | *(empty)* | PVS6 serial number. The password is its last 5 characters. If empty, it is read from the device |
| `-pvs-serial-cache` | `SERIAL_CACHE` | `$XDG_CACHE_HOME/pvs6-exporter/serial` | Where to cache a device-fetched serial (mode 0600). Empty disables on-disk caching |
| `-pvs-poll-interval` | `POLL_INTERVAL` | `30s` | Poll period (minimum 5s). The PVS scans its devices about every 30s, so polling faster gains little |
| `-pvs-timeout` | `TIMEOUT` | `20s` | Per-request timeout. `devices/list` takes about 5s on a 16-inverter system |
| `-pvs-max-staleness` | `MAX_STALENESS` | 3 × interval | Stop exporting an endpoint's data this long after its last successful poll |
| `-pvs-insecure-skip-verify` | `INSECURE_SKIP_VERIFY` | `true` | Skip TLS verification (the PVS cert is self-signed) |
| `-collector-unmapped-fields` | `UNMAPPED_FIELDS` | `true` | Also export numeric fields that have no dedicated metric (see below) |
| `-log-level` | `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

### Credentials

The firmware's owner login is `ssm_owner` / *last five characters of the PVS6
serial*. Where the serial comes from, in order of preference:

1. `-pvs-serial` / `PVS6_EXPORTER_SERIAL`, if set.
2. The cache file.
3. The device itself, which reports its serial without authentication. The
   result is written to the cache file.

If a login with a cached or fetched serial is rejected (for example because the
PVS was replaced), the exporter discards the cache and fetches the serial again.
A serial given by flag is never second-guessed.

## Metrics

All metrics are prefixed `sunpower_pvs_`. Values are converted to base units:
watts, watt-hours, bytes, seconds, and ratios rather than percent. When a
device doesn't report a field (an inverter asleep at night, for example), the
series is **omitted rather than exported as 0**. An inverter whose state is not
`working` also has its instantaneous readings omitted. The PVS keeps repeating a
disconnected inverter's last values, which would otherwise show a dead panel
producing normally. Its lifetime energy, state and data age are still
exported.

### Per inverter (`device_id` = inverter serial)

| Metric | Source field |
|---|---|
| `inverter_ac_power_watts` | `p_3phsum_kw` |
| `inverter_ac_current_amperes` | `i_3phsum_a` |
| `inverter_ac_voltage_volts` | `vln_3phavg_v` |
| `inverter_dc_power_watts` | `p_mpptsum_kw` or `p_mppt1_kw` |
| `inverter_dc_current_amperes` | `i_mppt1_a` |
| `inverter_dc_voltage_volts` | `v_mppt1_v` |
| `inverter_operating_frequency_hertz` | `freq_hz` |
| `inverter_energy_total_watt_hours` | `ltea_3phsum_kwh` (lifetime) |
| `inverter_heatsink_temperature_celsius` | `t_htsnk_degc` |
| `inverter_status_indicator` | `stat_ind` (0 = normal) |

### Per power meter (`device_id`, `mode` = `production`/`consumption`)

`power_meter_average_real_power_watts`,
`…_average_reactive_power_volt_amperes_reactive`,
`…_average_apparent_power_volt_amperes`,
`…_power_factor_real_power_per_apparent_power`, `…_ac_frequency_hertz`,
`…_net_energy_watt_hours`, `…_positive_energy_watt_hours`,
`…_negative_energy_watt_hours`, `…_ct_rated_current_amperes`,
`…_current_amperes`, `…_voltage_volts` (L1–L2), and the split-phase
`…_leg_real_power_watts`, `…_leg_current_amperes` and `…_leg_voltage_volts`
(with label `leg="1"|"2"`).

### Every device

| Metric | Meaning |
|---|---|
| `device_info{device_id, device_type, type, model, description, software_version, hardware_version, module_serial, module_sku, panel, interface, mode}` | Identity, always 1 |
| `device_state{device_id, device_type, model, state, software_version, type}` | 1 if `STATE` is `working`, else 0 (same labels as the SunPower-era exporter) |
| `device_data_age_seconds{device_id, device_type}` | How old the device's last sample is (see below) |
| `device_present{device_id, device_type}` | 1 if in the latest device list; 0 if it was seen earlier but has disappeared |
| `devices{device_type, state}` | Device counts |
| `device_field_value{device_id, device_type, field}` | Any other numeric field (raw), so data from newer firmware still shows up |

### Supervisor and system

- Data-logger stats from the device list, labelled `device_id`:
  `supervisor_communication_errors_total`, `supervisor_errors_total`,
  `supervisor_skipped_scans_total`, `supervisor_untransmitted_events_total`,
  `supervisor_uptime_seconds_total`, `supervisor_cpu_loadavg`,
  `supervisor_mem_used_bytes`, `supervisor_flash_storage_available_bytes` and
  `supervisor_scan_time_seconds`.
- From the VarServer: `system_uptime_seconds`, `system_cpu_usage_ratio`,
  `system_memory_usage_ratio`, `system_flash_usage_ratio`,
  `system_flash_wear_type_b`, `system_usb_erase_count`,
  `system_cell_connected`, `system_broadband_connected`,
  `system_cell_low_data_mode`, `system_telemetry_websocket_enabled`,
  `system_info{serial, model, …}`,
  `network_interface_state{interface, state}`, and `var_value{name}` for other
  numeric vars.
- Site aggregate: `site_pv_power_watts`, `site_net_power_watts`,
  `site_load_power_watts`, the matching `…_energy_watt_hours`, and
  storage/backup values. These are exported **only while `/sys/livedata` is
  populated**; `site_livedata_available` says whether it is. On many units it
  stays all-zero.
- Uplinks: `communication_interface_info{interface, internet, sms, state, link, status, …}`,
  `communication_interface_internet_up{interface}` (with `interface="system"`
  for the overall status) and `communication_interface_value{interface, field}`
  (cell signal, PLC speed).

The Wi-Fi SSID and WPA key are readable without authentication on this
firmware. They are **never** exported.

### Exporter health

`up` (whether the last `devices/list` poll succeeded), plus
`poll_success{endpoint}`, `poll_duration_seconds{endpoint}`,
`poll_errors_total{endpoint}`,
`last_poll_success_timestamp_seconds{endpoint}` (host clock),
`logins_total{result}`, `poll_interval_seconds`, `clock_offset_seconds`, and
the standard Go and process metrics.

## Clock handling

The PVS6 timestamps its data with its own clock. On an isolated unit with no NTP
that clock drifts or can be wrong outright. The exporter therefore:

- **never** uses device timestamps as sample timestamps. Samples carry the
  Prometheus scrape time.
- computes `device_data_age_seconds` as `CURTIME − DATATIME`, two readings of
  the same device clock, so an offset cancels out.
- exports `clock_offset_seconds` (device minus host) so drift is visible.

## Example alerts

These rules were tuned against a real winter day on a 16-panel system
(December, San Francisco). That day included a dropcloth over one panel, one
inverter unplugged and re-plugged, a 90-minute chimney shadow, and
late-afternoon shading across seven panels. The table shows what each rule
did:

| Event | Signature | `PanelDead` | `InverterOffline` | `PanelLowDailyEnergy` |
|---|---|---|---|---|
| Panel covered, 45 min | `working`, **0.02** × median | fires (after 20 min) | — | — (0.92 of median for the day) |
| Inverter unplugged, 20 min | `error` after ~5 min; last readings repeated by the PVS | — | fires (after 10 min) | — |
| Chimney shadow, ~90 min | `working`, down to **0.094** × median | — | — | — (0.77 for the day) |
| Afternoon shading, 7 panels, until the whole roof went into shade (~14:40) | `working`, down to **0.071** × median | — | — | — |
| Dusk (median below 50 W from 14:40) | inverters sleep one by one | — (guarded) | — (guarded) | — |
| Re-plugged inverter | `working` again ~8 min after reconnect (grid-reconnect delay), ramps from 0 W | — | clears | — |

**How the rules were chosen:**

- **A dead panel only shows up as low power.** A fully covered panel's
  inverter stays `working`, reports fresh data and `stat_ind` 0, and puts out
  a few watts. So the only signal is its power compared with its neighbours'.
  The threshold has to sit below the deepest *shade*. Here that was 0.02 for
  the cloth against 0.071 for afternoon shade. 0.04 leaves about 2× margin on
  each side, and a truly dead panel (about 0) has more. A higher median guard
  doesn't help: the deepest shade occurred while the median was still above
  100 W. The margin is thin, so check your own site's shading minimum with
  `min_over_time((sunpower_pvs_inverter_ac_power_watts / on() group_left() quantile(0.5, sunpower_pvs_inverter_ac_power_watts))[1d:1m])`.
  Revisit in summer, when the shadows move.
- **A dead inverter shows up as a change of state, not low power.** The PVS
  marks it `error` after about 5 minutes and keeps repeating its last
  readings. The exporter drops those readings, but the state is the reliable
  signal. The rule requires most peers to be `working` and the median above
  50 W, so dusk (when shaded panels sleep first) and grid outages (when all
  inverters drop together) don't fire it.
- **Underperformance is best judged on daily energy.** Shading pushed
  instantaneous power below 0.6 × median for 54 minutes and more on the
  shaded panels, and summer shadows last longer. A daily total smooths that
  out: the most-shaded panel still made 77% of the median panel's energy. A
  `for: 2h` power rule is therefore not used.

```yaml
groups:
- name: pvs6
  rules:
  - alert: PVS6Down
    expr: sunpower_pvs_up == 0
    for: 10m

  # Inverter stopped communicating (failed, disconnected, tripped) while its
  # peers are producing.
  - alert: InverterOffline
    expr: |
      sunpower_pvs_device_state{device_type="Inverter"} == 0
      and on() (sum(sunpower_pvs_device_state{device_type="Inverter"})
                > 0.5 * count(sunpower_pvs_device_state{device_type="Inverter"}))
      and on() (quantile(0.5, sunpower_pvs_inverter_ac_power_watts) > 50)
    for: 10m

  # Inverter dropped out of the PVS device list entirely.
  - alert: InverterMissing
    expr: sunpower_pvs_device_present{device_type="Inverter"} == 0
    for: 30m

  # Panel producing essentially nothing while its inverter reports normally
  # (covered, broken, disconnected on the DC side).
  - alert: PanelDead
    expr: |
      sunpower_pvs_inverter_ac_power_watts
        < on() group_left() (0.04 * quantile(0.5, sunpower_pvs_inverter_ac_power_watts))
      and on() (quantile(0.5, sunpower_pvs_inverter_ac_power_watts) > 50)
    for: 20m

  # Panel's energy over the last day well below the median panel's: chronic
  # soiling, degradation, new shading.
  - alert: PanelLowDailyEnergy
    expr: |
      increase(sunpower_pvs_inverter_energy_total_watt_hours[1d])
        < on() group_left() (0.5 * quantile(0.5, increase(sunpower_pvs_inverter_energy_total_watt_hours[1d])))
    for: 2h

  # The PVS has found a way back onto the Internet (WAN, Wi-Fi, PLC or cellular).
  - alert: PVS6InternetReachable
    expr: sunpower_pvs_communication_interface_internet_up == 1
```

`PanelLowDailyEnergy` depends on the lifetime-energy counter only ever going
up. AC modules lose a few watt-hours from that counter when they lose power.
The exporter absorbs such drops (up to 1 kWh) by holding the previous highest
value, so Prometheus doesn't mistake them for a counter reset. That holds only
within one exporter run: if the exporter restarts during the few minutes
after a reconnect, one spurious reset is still possible.

## Deployment

A systemd unit is in [contrib/systemd](contrib/systemd/).

## Credits

This exporter builds on the work of others:

- **Dolf Starreveld**, ["PVS6 access and API"](https://starreveld.com/techblog/pages/solar/pvs/access-and-api/):
  access to and documentation of the PVS6 local API.
- **SunStrong Management**, [`pypvs`](https://github.com/SunStrong-Management/pypvs):
  the reference client and the VarServer, `dl_cgi` and WebSocket
  documentation for the new firmware.
- **Gino Ledesma**, [`sunpower-pvs-exporter`](https://github.com/ginoledesma/sunpower-pvs-exporter)
  (MIT): the SunPower-era exporter whose metric names and dashboards this one
  keeps compatible, and its [DeviceList field notes](https://github.com/ginoledesma/sunpower-pvs-exporter/blob/master/sunpower_pvs_notes.md).
  Also its fork at [aqua/sunpower-pvs-exporter](https://github.com/aqua/sunpower-pvs-exporter).

SunPower and SunStrong are trademarks of their respective owners. This project
is not affiliated with either.

## License

This project is the work of a large language model, supervised by a human and
whose specifications were informed by the work of others (see
[Credits](#credits)). As of this writing in late 2026, the legal
copyrightability of works created by LLMs remains uncertain. To the extent
copyright ultimately can attach to LLM-created works, it is offered to the
public under the terms of the MIT license (see [LICENSE](LICENSE)).
