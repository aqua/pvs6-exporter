# SunPower / SunStrong PVS6 Local API (SunStrong firmware ≥ 2025.06)

This document describes the local monitoring API of a **SunPower PVS6**
supervisor running the post-acquisition **SunStrong** firmware. It was worked
out by testing one unit on software build `2025.10` (build 61846, served by
lighttpd 1.4.67) and checking against SunStrong's reference client. It is what
`pvs6-exporter` implements.

Serial numbers, MAC addresses and similar values below are **placeholders**.
`172.27.153.1` is the fixed address every PVS6 uses on its LAN port.

Credits: this builds directly on Dolf Starreveld's
[PVS6 access and API](https://starreveld.com/techblog/pages/solar/pvs/access-and-api/)
write-up, SunStrong Management's [`pypvs`](https://github.com/SunStrong-Management/pypvs)
client and documentation, and Gino Ledesma's
[DeviceList field notes](https://github.com/ginoledesma/sunpower-pvs-exporter/blob/master/sunpower_pvs_notes.md)
from the SunPower era. See [§10](#10-references).

---

## 1. Authentication

```
GET https://172.27.153.1/auth?login
Authorization: basic <base64("ssm_owner:" + last 5 characters of the PVS6 serial)>
```

- The username is the literal string **`ssm_owner`**.
- The password is the **last five characters of the PVS6 serial number**. For
  serial `ZT000000000000A1234` it is `A1234`, and the header is
  `Authorization: basic c3NtX293bmVyOkExMjM0`.
- The scheme name is case-insensitive (`basic` and `Basic` both work).

On success the PVS returns `200` with the body `{"session":"<64-char token>"}`
and `Set-Cookie: session=<token>; Secure; HttpOnly`. Send that cookie on every
authenticated request. A wrong password returns
`401 {"status": 401, "description" : "Unauthorized"}`.

To log out: `GET /auth?logout` with the Authorization header (returns `204`).
**Logging out invalidates every session for the account**, not just the
caller's: a logout by one client forces all other clients to log in again.
Long-running pollers should therefore never log out, and must expect their
session to be ended by other clients at any time.

### Session behaviour

- **An expired or invalid session is reported differently by the two APIs.**
  The VarServer (`/vars`) returns
  `401 {"status":401,"description":"Unauthorized","errorcode":"0x0012"}`. The
  `dl_cgi` routes return `403 {"error":"Unauthorized"}`. A client must log in
  again on **both** 401 and 403. (The reference client re-authenticates only on
  401 and 500.) `dl_cgi` also returns 403 for a non-existent path, so retry
  only once.
- Several sessions can be valid at once. Logging in again does not invalidate
  earlier sessions.
- Lifetime is not well characterized. In testing, a session used every 30 s
  stayed valid for 25+ minutes, and sessions idle for 21 minutes were still
  valid; a poller using one session every 30 s ran overnight (7+ hours)
  without needing to log in again. One earlier session was rejected after
  about 13 minutes, possibly because another client logged out (see above). Treat sessions as able to expire at any time, and
  log in again whenever a request is rejected.

### Finding the serial without the sticker

Two endpoints report the serial **without authentication**:

```
GET /cgi-bin/dl_cgi/supervisor/info       → {"supervisor":{"SERIAL":"ZT…", "BUILD":61846, …}}
GET /vars?name=/sys/info/serialnum        → {"values":[{"name":"/sys/info/serialnum","value":"ZT…"}],"count":1}
```

> **Security note.** Before login, `/vars?match=info` also returns the onboard
> Wi-Fi access point's SSID and **WPA key**. Anyone on the LAN segment can read
> them. `pvs6-exporter` never exports either value.

---

## 2. Physical / network setup

- The PVS6 has two Ethernet ports. The **LAN/installer** port serves the API at
  **`172.27.153.1`** and does **not** run DHCP for clients. Give the host a
  static address in `172.27.153.0/24`.
- The **WAN** port expects upstream DHCP and is how the unit normally phones
  home. It is not needed for local access.
- HTTP (80) and HTTPS (443) serve the same API. The HTTPS certificate is
  self-signed (`CN=pvs.local`, `O=SunStrong Management LLC`).

| Port | Service | Notes |
|------|---------|-------|
| 53   | dnsmasq | not used |
| 80   | http    | API |
| 443  | https   | API, self-signed |
| 9002 | WebSocket++ 0.8.2 | telemetry push (§7) |

### Isolating the unit

To keep the vendor from changing the firmware or turning off the local API,
operators may keep the PVS6 off the Internet. The unit has **four** possible
uplinks, and `communication/interfaces` (§6) reports each one: `wan`
(Ethernet), `sta0` (Wi-Fi client), `plc` (powerline bridge) and **`cell`**.
Some units have a **cellular modem with a SIM card** (`modem: MODEM_OK`,
`sim: SIM_READY`). Leaving the WAN port unplugged does not stop it from
connecting if the carrier registers it. Monitor `internet` on every interface;
`pvs6-exporter` exports this as `communication_interface_internet_up`.

An isolated unit has **no time sync**, so its clock drifts (§8).

---

## 3. Firmware generations

- Firmware **after 2025.06** added the VarServer key/value API (`/vars`,
  `/auth`) and made the legacy `dl_cgi` API require authentication.
- The legacy query form `GET /cgi-bin/dl_cgi?Command=DeviceList` returns **403
  even with a valid session** (GET and POST) on 2025.10. It has been removed.
  Use the path-style routes in §6, which need build 61840 or later.

---

## 4. VarServer: `/vars`

The VarServer is a flat key/value store addressed by path. All queries are
`GET` requests carrying the session cookie. (The reference client sends the same
parameters as a form-encoded `POST` body; the two forms are equivalent.) Leave
`/` and `,` unescaped in var names.

| Query | Meaning |
|-------|---------|
| `?name=/a,/b` | Fetch the listed vars |
| `?match=<substr>` | Every var whose name contains `<substr>` (`match=/` returns all) |
| `…&fmt=obj` | Return a flat `{name: value}` object instead of the `values` list |
| `?match=<substr>&fmt=obj&cache=<id>` | Run the query, return its result, and save the query under `<id>` |
| `?fmt=obj&cache=<id>` | Re-run a saved query (cheaper than `match=`) |
| `?set=/path=value` | Set a var |

Response shapes:

- Default: `{"values":[{"name":…,"value":…},…],"count":N}`.
- With `fmt=obj`: `{"/sys/info/model":"PVS6",…}`.

Values are usually JSON strings, but some are numbers. A query that matches
nothing, **and a read of an unknown cache id**, both return
`400 {"status": 400, "description" : "Bad request", "errorcode" : "0x0040"}`.

Caches are **global to the device**: a cache created in one session can be
read from another. They are presumably lost on reboot, so a client should
create the cache again whenever it gets `0x0040`.

### Namespaces (79 vars at night, 271 by day, on a PV-only PVS6 with 16 inverters)

| Prefix | Contents |
|---|---|
| `/sys/info/` | `serialnum, model, hwrev, sw_rev, fwrev, boardtype, uptime` (seconds, float), `lmac`, `sys_type` (`PV-only`), `finance_type`, `active_interface`, `active_interface_mac`, `ram_usage`, `flash_usage`, `cpu_usage` (percent), plus the sensitive `ssid` and `wpa_key` |
| `/sys/devices/meter/<n>/` | Per-meter readings in camelCase (`p3phsumKw, q3phsumKvar, s3phsumKva, totPfRto, freqHz, v12V, v1nV, v2nV, i1A, i2A, p1Kw, p2Kw, netLtea3phsumKwh, posLtea3phsumKwh, negLtea3phsumKwh, ctSclFctr, prodMdlNm, sn, msmtEps`). `msmtEps` is an ISO-8601 timestamp aligned to **5-minute** boundaries; `devices/list` has fresher meter data |
| `/sys/devices/inverter/<n>/` | Per-inverter readings, **present only while the inverters are awake** (12 vars each: `p3phsumKw, i3phsumA, vln3phavgV, pMppt1Kw, iMppt1A, vMppt1V, freqHz, ltea3phsumKwh, tHtsnkDegc, prodMdlNm, sn, msmtEps`). `<n>` is an index, not a serial; use `sn` to match. Like the meter vars, these refresh only every **5 minutes**, so `devices/list` is fresher |
| `/sys/livedata/` | Site aggregate: `time, pv_p, pv_en, net_p, net_en, site_load_p, site_load_en, ess_p, ess_en, soc, backupTimeRemaining, midstate`. Power (`*_p`) is in kW and energy (`*_en`) in kWh; positive `net_p` means importing. **All zero with `time=0` on the test unit, even at midday with about 3 kW of production**; presumably populated only in some configurations (it may depend on the telemetry WebSocket) |
| `/sys/toggle_cell/` | `cell_connected, broadband_connected, low_data_mode` |
| `/sys/telemetryws/enable` | `1` when the port-9002 telemetry WebSocket is enabled |
| `/sys/pvs/` | `flashwear_type_b` (hex, e.g. `0x02`), `usb_erase_count` |
| `/net/<if>/state` | `wwan0, wan0, wan1, sta0` link states (`N/A`, `idle`, …) |
| `/network/report/send`, `/metrics/network/interface_report_request` | Flags |

`match=inverter/data` (per-inverter JSON in pypvs's `LocalAPI.md`) returned
nothing on the test unit. The per-inverter vars above hold the same readings.

### Reading the field names

The meter and inverter field names look like gibberish, but they are
abbreviations run together in a fixed order: quantity, then which phase or
point, then unit. The VarServer writes them in camelCase (`p3phsumKw`), and
`devices/list` (§5) writes the same names in snake_case (`p_3phsum_kw`).

| Part | Meaning |
|---|---|
| `p` | Real (active) power |
| `q` | Reactive power |
| `s` | Apparent power |
| `i` | Current |
| `v` | Voltage |
| `t` | Temperature |
| `freq` | AC line frequency |
| `3phsum` | Summed over all phases (the total; on a split-phase home system, both legs) |
| `3phavg` | Averaged over all phases |
| `1`, `2` | Leg 1 or leg 2 of a split-phase (120/240 V) service |
| `ln`, `1n`, `2n` | Measured line-to-neutral (any leg, leg 1, leg 2) |
| `12` | Measured line-to-line, leg 1 to leg 2 (the 240 V figure) |
| `Mppt1` | DC input 1 of the inverter, i.e. the panel. Named after its maximum power point tracker (MPPT); these modules have one |
| `Htsnk` | Heatsink (the inverter's internal temperature point) |
| `ltea` | Lifetime total energy accumulated |
| `net`, `pos`, `neg` | Lifetime energy net, in the positive direction, or in the negative direction |
| `tot` | Total |
| `Pf` / `pf` | Power factor |
| `Rto` | Ratio (unitless) |
| `ct`, `Scl`, `Fctr` | Current transformer (the clamp-on sensor), scale, factor |
| `Kw`, `Kvar`, `Kva`, `Kwh` | Units: kilowatts, kilovolt-amperes reactive, kilovolt-amperes, kilowatt-hours |
| `A`, `V`, `Hz`, `Degc` | Units: amperes, volts, hertz, degrees Celsius |

Every field, decoded:

| VarServer name | `devices/list` name | Meaning | Unit | On |
|---|---|---|---|---|
| `p3phsumKw` | `p_3phsum_kw` | Real power, total | kW | meter, inverter (AC output) |
| `q3phsumKvar` | `q_3phsum_kvar` | Reactive power, total | kvar | meter |
| `s3phsumKva` | `s_3phsum_kva` | Apparent power, total | kVA | meter |
| `totPfRto` | `tot_pf_rto` | Power factor (real ÷ apparent) | ratio | meter |
| `freqHz` | `freq_hz` | AC frequency | Hz | meter, inverter |
| `v12V` | `v12_v` | Voltage, leg 1 to leg 2 | V | meter |
| `v1nV`, `v2nV` | `v1n_v`, `v2n_v` | Voltage, each leg to neutral | V | meter (consumption) |
| — | `i_a` | Current | A | meter (production) |
| `i1A`, `i2A` | `i1_a`, `i2_a` | Current on each leg | A | meter |
| `p1Kw`, `p2Kw` | `p1_kw`, `p2_kw` | Real power on each leg | kW | meter |
| `netLtea3phsumKwh` | `net_ltea_3phsum_kwh` | Lifetime net energy (can be negative) | kWh | meter |
| `posLtea3phsumKwh`, `negLtea3phsumKwh` | `pos_ltea_3phsum_kwh`, `neg_ltea_3phsum_kwh` | Lifetime energy in each direction | kWh | meter |
| `ctSclFctr` | `ct_scl_fctr` (also `CAL0`) | Current-transformer rating | A | meter |
| `i3phsumA` | `i_3phsum_a` | AC output current | A | inverter |
| `vln3phavgV` | `vln_3phavg_v` | AC voltage, line-to-neutral, averaged | V | inverter |
| `pMppt1Kw` | `p_mppt1_kw` (older firmware `p_mpptsum_kw`) | DC input power from the panel | kW | inverter |
| `vMppt1V`, `iMppt1A` | `v_mppt1_v`, `i_mppt1_a` | DC input voltage and current from the panel | V, A | inverter |
| `ltea3phsumKwh` | `ltea_3phsum_kwh` | Lifetime energy produced | kWh | inverter |
| `tHtsnkDegc` | `t_htsnk_degc` | Heatsink temperature | °C | inverter |
| — | `stat_ind` | Status indicator code (0 = normal) | code | inverter |
| `prodMdlNm` | `MODEL` | Product model name | — | meter, inverter |
| `sn` | `SERIAL` | Serial number | — | meter, inverter |
| `msmtEps` | `DATATIME` | Time of the measurement (ISO-8601, device clock) | — | meter, inverter |

The `3ph` names are inherited from three-phase commercial equipment. On a
residential split-phase service, "sum" is simply the total across both legs.
On the inverters, the `3phsum` and `3phavg` values are just the module's one
AC output.

---

## 5. `devices/list`: the primary data source

```
GET /cgi-bin/dl_cgi/devices/list        (session cookie required)
→ {"result":"succeed","devices":[ … ]}
```

The response takes about **4–5 seconds** on a system with 16 inverters. Every
device has `DEVICE_TYPE`, `SERIAL`, `STATE` (`working` or `error`),
`STATEDESCR`, `MODEL`, `SWVER` and `CURTIME`, and usually `DATATIME`. Values
are mostly strings, except `slave` and `panid` (numbers) and `ISDETAIL`
(boolean).

`DATATIME` (when the device's current sample was taken) and `CURTIME` (when the
list was generated) use the format `YYYY,MM,DD,HH,MM,SS` in UTC, **according to
the PVS clock** (§8).

### Supervisor (`DEVICE_TYPE: "PVS"`)

`DETAIL, STATE, SERIAL, MODEL ("PV Supervisor PVS6"), HWVER, SWVER, DATATIME,
CURTIME, panid` and data-logger counters:

| Field | Meaning |
|---|---|
| `dl_comm_err` | Communication errors since boot (grows quickly while inverters are asleep) |
| `dl_err_count` | Errors |
| `dl_skipped_scans` | Skipped scans |
| `dl_scan_time` | Scan interval, seconds |
| `dl_untransmitted` | Events queued for upload |
| `dl_uptime` | Data-logger uptime, seconds |
| `dl_cpu_load` | Load average |
| `dl_mem_used`, `dl_flash_avail` | KiB |

The supervisor's `DATATIME` updates **much less often** than the meters' (tens
of minutes apart were observed), so these counters can be stale.

### Power meter (`DEVICE_TYPE: "Power Meter"`)

`TYPE` is `PVS5-METER-P` (production) or `PVS5-METER-C` (consumption). The
serial ends in `p` or `c` to match.

| Field | Meaning |
|---|---|
| `p_3phsum_kw`, `q_3phsum_kvar`, `s_3phsum_kva` | Real, reactive and apparent power |
| `tot_pf_rto` | Power factor |
| `freq_hz` | Line frequency |
| `net_ltea_3phsum_kwh` | Lifetime net energy (can be negative) |
| `pos_ltea_3phsum_kwh`, `neg_ltea_3phsum_kwh` | Lifetime energy in each direction (consumption meter) |
| `i_a` | Current (production meter) |
| `i1_a`, `i2_a`, `v1n_v`, `v2n_v`, `p1_kw`, `p2_kw` | Per-leg (split-phase) current, voltage and power (consumption meter) |
| `v12_v` | L1–L2 voltage |
| `ct_scl_fctr`, `CAL0` | CT rating, amperes |
| `interface, slave, origin, OPERATION, DESCR, MODEL, SWVER` | Identity |

If the consumption meter's CTs are not installed, it reports voltages but zero
current and power.

### Inverter (`DEVICE_TYPE: "Inverter"`)

Identity fields: `SERIAL, TYPE (SOLARBRIDGE), MODEL (AC_Module_Type_E),
DESCR, hw_version, interface (mime), PANEL (e.g. SPR-X21-335-BLK-E-AC), SWVER,
slave, origin, OPERATION`, and on some units `module_serial/MOD_SN` and
`module_sku/NMPLT_SKU`.

Telemetry, present while the module reports. This is the complete set
observed at midday on firmware 2025.10 with `AC_Module_Type_E` modules. No
other fields appear in daylight.

| Field | Meaning |
|---|---|
| `p_3phsum_kw` | AC power |
| `ltea_3phsum_kwh` | Lifetime energy |
| `i_3phsum_a`, `vln_3phavg_v` | AC current, voltage |
| `p_mpptsum_kw` (older) or `p_mppt1_kw` | DC (panel) power |
| `i_mppt1_a`, `v_mppt1_v` | DC current, voltage |
| `t_htsnk_degc` | Heatsink temperature |
| `freq_hz` | AC frequency |
| `stat_ind` | Status code (`0` = normal) |

**Failure signatures** (tested by covering one panel and unplugging one
inverter, in sun):

| Situation | `STATE` | `DATATIME` | Telemetry in `devices/list` |
|---|---|---|---|
| Panel fully covered (dropcloth) | stays **`working`** | keeps updating | Live: AC about 4.6 W against about 195 W for its neighbours, DC still about 41–49 V, `stat_ind` 0 |
| Inverter disconnected | `error` once its last sample is about **5 minutes** old (about 2 missed refreshes) | stops updating | **Last readings repeated indefinitely** (e.g. 186.9 W), with the device still listed |
| Night | `error` | absent | absent |

So a dead *panel* can only be detected by comparing its power with its
neighbours, and a dead *inverter* by its state or data age.

**Lifetime-energy regression:** after the inverter was reconnected, its
`ltea_3phsum_kwh` resumed **6.3 Wh below** the last value it had reported
before disconnection (2667.0150 → 2667.0087). The module evidently saves the
counter only periodically and loses whatever accumulated since the last save.
The next samples rose again normally. Any consumer that treats the field as a
monotonic counter (Prometheus `increase()`/`rate()`) must absorb such small
drops, or a single one reads as the whole lifetime (about 2.67 MWh) being
produced at once.

**Recovery:** after reconnection the inverter returned to `working` after
about **8 minutes** (consistent with the standard grid-reconnect delay). It
first reported 0 W, then ramped up. A consumer must
not trust readings from an inverter in `error`.

Inverter readings refresh about every **150 s**, even though the meters and
the list itself update more often. AC and DC readings are not sampled at
the same instant: under shading, AC was sometimes reported above DC.

**Midday:** all 16 inverters were `working`, each with the same field set.
Their `p_3phsum_kw` summed to within 0.2% of the production meter's
`p_3phsum_kw` (2942 W vs 2948 W). Each inverter's `DATATIME` was 40–70 s
behind `CURTIME`, in groups of about 15 s, which reflects the PVS scanning
the inverters in batches.

**Dawn behaviour:** observed in December, about 30 minutes after sunrise
under rain. All inverters switched to `STATE=working` together and reported the
full telemetry set above, with `p_mppt1_kw` (not `p_mpptsum_kw`) on this
firmware. Output was about 2 W each, `i_3phsum_a` was `0` and DC was about
32 V. Each inverter's `DATATIME` was about 40–60 s behind `CURTIME`.

**Night behaviour:** AC modules are powered by their panels. After dark every
inverter reports `STATE=error` with **no telemetry and no `DATATIME`**, while
the meters keep working. This is normal. On older firmware, an inverter in
`error` could still carry its last (stale) readings, so compare `DATATIME`
before trusting them.

---

## 6. Other `dl_cgi` routes

| Route | Auth | Returns |
|---|---|---|
| `supervisor/info` | open | `SWVER, SERIAL, MODEL, BUILD, FWVER, SCVER, EASICVER, SCBUILD, WNSERIAL, WNMODEL, WNVER` |
| `communication/interfaces` | open | Per-uplink status (below) |
| `network/interfaces` | cookie | Interface aliases: `CELL=3g-cell, LAN=eth1.0, PLC=eth0, WAN=eth1.1, WIFI=sta0` |
| `network/powerProduction` | cookie | `{"result":"failed","powerProduction":"On"}` on the test unit |

`communication/interfaces` returns
`{"networkstatus":{"interfaces":[…],"system":{…},"ts":"<unix seconds>"}}`.
Every interface has `interface`, `internet` (`up`/`down`), `sms` and `ipaddr`,
plus:

| Interface | Extra fields |
|---|---|
| `wan` | `link, mode, state` |
| `plc` | `link, pairing, speed, state` |
| `sta0` | `ssid, status` |
| `cell` | `is_alwayson, is_primary, link, modem, provider, signal, sim, state, status` |

`system` gives the active uplink (`interface`, `interface_name`) and the
overall `internet` and `sms` status.

Routes such as `/devices`, `/energy` and `/meter_info` do not exist; they return
403 for an unknown path.

---

## 7. Telemetry WebSocket (port 9002)

From pypvs's `pvs_websocket.py`:

- URL `ws://<host>:9002` (no path, no cookie, no subscribe message; the client
  only reads).
- Enable it first with `set=/sys/telemetryws/enable=1`.
- Frames are JSON. Frames with `notification == "power"` carry a `params`
  object with the same fields as `/sys/livedata` (`time` may be in seconds or
  milliseconds).
- pypvs treats the feed as stale after 90 s without a frame.

On the test unit (`/sys/telemetryws/enable` = `0`) the socket completes its
handshake but sends no frames: at night, at dawn, or at midday with about
3 kW of production. This
matches `/sys/livedata`, which also stays all-zero during production. Whether
enabling the feed populates either was not tested, because that requires
writing to the device. `pvs6-exporter` does not use it.

---

## 8. Clock

The PVS timestamps everything with its own clock. The cloud no longer serves
it, and an isolated unit has **no NTP**, so the clock drifts: minutes of
offset were seen within hours. Recommendations:

- Do not use device timestamps as sample times.
- Measure staleness as **`CURTIME − DATATIME`** from the same `devices/list`
  entry. Both values come from the device clock, so the offset cancels out.
- If needed, estimate the offset as the newest `CURTIME` (or
  `communication/interfaces` `ts`) minus host time when the response arrives.

---

## 9. Polling guidance

- One `devices/list`, one cached `/vars` read and one
  `communication/interfaces` per cycle takes about 7–10 s in total. The PVS
  rescans its devices about every 30 s (`dl_scan_time`), so polling every 30
  to 60 s loses nothing.
- Create a `/vars` cache once (`match=/&fmt=obj&cache=<id>`) and read it with
  `fmt=obj&cache=<id>`.
- Poll on a schedule and serve the results from memory. Don't hit the device
  on every Prometheus scrape.

---

## 10. References

- Dolf Starreveld, "PVS6 access and API":
  https://starreveld.com/techblog/pages/solar/pvs/access-and-api/
- SunStrong Management, `pypvs` (reference client): https://github.com/SunStrong-Management/pypvs
  - `doc/LocalAPI.md`: VarServer and `/auth`
  - `doc/dl_cgi.md`: path-style `dl_cgi` with authentication
  - `doc/VarServer-variables-public-pvs6.csv`: PVS6 variable catalog
  - `src/pypvs/pvs_websocket.py`: WebSocket protocol
- Gino Ledesma, `sunpower-pvs-exporter` and its DeviceList field notes (legacy
  firmware): https://github.com/ginoledesma/sunpower-pvs-exporter
  ([notes](https://github.com/ginoledesma/sunpower-pvs-exporter/blob/master/sunpower_pvs_notes.md)).
  Fork: https://github.com/aqua/sunpower-pvs-exporter

## Appendix: curl walkthrough

```sh
HOST=172.27.153.1
SERIAL=$(curl -sk "https://$HOST/cgi-bin/dl_cgi/supervisor/info" \
         | sed -n 's/.*"SERIAL":[^"]*"\([^"]*\)".*/\1/p')
AUTH=$(printf 'ssm_owner:%s' "${SERIAL: -5}" | base64)

curl -sk -c cookies.txt -H "Authorization: basic $AUTH" "https://$HOST/auth?login"
curl -sk -b cookies.txt "https://$HOST/cgi-bin/dl_cgi/devices/list"
curl -sk -b cookies.txt "https://$HOST/vars?match=/&fmt=obj&cache=mycache"
curl -sk -b cookies.txt "https://$HOST/vars?fmt=obj&cache=mycache"
curl -sk "https://$HOST/cgi-bin/dl_cgi/communication/interfaces"
```
