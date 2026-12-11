package pvs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Device type values reported in the DEVICE_TYPE field of devices/list.
const (
	DeviceTypeSupervisor = "PVS"
	DeviceTypeMeter      = "Power Meter"
	DeviceTypeInverter   = "Inverter"
)

// timeLayout is the PVS's "YYYY,MM,DD,HH,MM,SS" timestamp format (DATATIME,
// CURTIME). Values are in UTC *according to the device's own clock*, which must
// not be trusted: an isolated PVS6 has no time sync.
const timeLayout = "2006,01,02,15,04,05"

// Device is one entry of the devices/list response. The firmware returns a flat
// object whose values are a mix of JSON strings, numbers and booleans; all of
// them are kept as strings so that no field is lost, and typed accessors parse
// on demand.
type Device struct {
	Fields map[string]string
}

// Get returns the raw string value of a field.
func (d Device) Get(key string) (string, bool) {
	v, ok := d.Fields[key]
	return v, ok
}

// Str returns a field's value, or "" if absent.
func (d Device) Str(key string) string { return d.Fields[key] }

// Float parses a field as a float64. ok is false if the field is absent or not
// numeric.
func (d Device) Float(key string) (float64, bool) {
	v, ok := d.Fields[key]
	if !ok {
		return 0, false
	}
	return ParseFloat(v)
}

// Time parses a PVS-format timestamp field (DATATIME, CURTIME).
func (d Device) Time(key string) (time.Time, bool) {
	v, ok := d.Fields[key]
	if !ok {
		return time.Time{}, false
	}
	t, err := ParseTime(v)
	return t, err == nil
}

// Serial is the device's SERIAL field.
func (d Device) Serial() string { return d.Fields["SERIAL"] }

// Type is the device's DEVICE_TYPE field ("PVS", "Power Meter", "Inverter").
func (d Device) Type() string { return d.Fields["DEVICE_TYPE"] }

// State is the device's STATE field ("working", "error", ...).
func (d Device) State() string { return d.Fields["STATE"] }

// DataAge is how stale the device's last data sample is: CURTIME - DATATIME.
// Both timestamps come from the same (untrusted) device clock, so their
// difference is meaningful even when the clock itself is wrong.
func (d Device) DataAge() (time.Duration, bool) {
	cur, ok1 := d.Time("CURTIME")
	data, ok2 := d.Time("DATATIME")
	if !ok1 || !ok2 {
		return 0, false
	}
	return cur.Sub(data), true
}

// MeterMode classifies a power meter as "production" or "consumption" from its
// TYPE suffix (PVS5-METER-P / PVS5-METER-C), falling back to the serial's last
// character, or "unknown".
func (d Device) MeterMode() string {
	t := strings.ToUpper(d.Fields["TYPE"])
	switch {
	case strings.HasSuffix(t, "-P"):
		return "production"
	case strings.HasSuffix(t, "-C"):
		return "consumption"
	}
	s := d.Serial()
	if s != "" {
		switch s[len(s)-1] {
		case 'p', 'P':
			return "production"
		case 'c', 'C':
			return "consumption"
		}
	}
	return "unknown"
}

// ParseFloat parses a PVS numeric value. It accepts plain decimals and
// 0x-prefixed hex (used by a few VarServer vars such as flashwear_type_b).
func ParseFloat(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		u, err := strconv.ParseUint(s[2:], 16, 64)
		if err != nil {
			return 0, false
		}
		return float64(u), true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// ParseTime parses a "YYYY,MM,DD,HH,MM,SS" PVS timestamp as UTC.
func ParseTime(s string) (time.Time, error) {
	return time.ParseInLocation(timeLayout, strings.TrimSpace(s), time.UTC)
}

// DeviceList is the parsed devices/list response.
type DeviceList struct {
	Result  string
	Devices []Device
}

// ParseDeviceList decodes a devices/list response body.
func ParseDeviceList(body []byte) (*DeviceList, error) {
	var raw struct {
		Result  string            `json:"result"`
		Devices []json.RawMessage `json:"devices"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decoding devices/list: %w", err)
	}
	if raw.Result != "" && raw.Result != "succeed" {
		return nil, fmt.Errorf("devices/list result %q", raw.Result)
	}
	out := &DeviceList{Result: raw.Result, Devices: make([]Device, 0, len(raw.Devices))}
	for i, rd := range raw.Devices {
		fields, err := flattenObject(rd)
		if err != nil {
			return nil, fmt.Errorf("devices/list entry %d: %w", i, err)
		}
		out.Devices = append(out.Devices, Device{Fields: fields})
	}
	return out, nil
}

// flattenObject decodes a JSON object into string values. Scalars are
// stringified (numbers keep their exact text); nested objects/arrays are kept
// as compact JSON.
func flattenObject(data []byte) (map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = stringify(v)
	}
	return out, nil
}

func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}
