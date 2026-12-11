package pvs

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Vars is a set of VarServer variables, keyed by full path (e.g.
// "/sys/info/uptime").
type Vars map[string]string

// Float parses a var as a number.
func (v Vars) Float(name string) (float64, bool) {
	s, ok := v[name]
	if !ok {
		return 0, false
	}
	return ParseFloat(s)
}

// ParseVars decodes a VarServer response in either the default
// {"values":[{"name":..,"value":..}],"count":N} shape or the fmt=obj flat
// {name:value} shape.
func ParseVars(body []byte) (Vars, error) {
	fields, err := flattenObject(body)
	if err != nil {
		return nil, fmt.Errorf("decoding vars: %w", err)
	}
	if list, ok := fields["values"]; ok && strings.HasPrefix(list, "[") {
		var vals []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(list), &vals); err != nil {
			return nil, fmt.Errorf("decoding vars values: %w", err)
		}
		out := make(Vars, len(vals))
		for _, nv := range vals {
			var v any
			if err := json.Unmarshal(nv.Value, &v); err != nil {
				return nil, fmt.Errorf("decoding var %s: %w", nv.Name, err)
			}
			out[nv.Name] = stringify(v)
		}
		return out, nil
	}
	return Vars(fields), nil
}

// CommInterface is one entry of communication/interfaces' interface list.
type CommInterface struct {
	Fields map[string]string
}

// Name returns the interface name (wan, plc, sta0, cell, ...).
func (c CommInterface) Name() string { return c.Fields["interface"] }

// CommInterfaces is the parsed communication/interfaces response.
type CommInterfaces struct {
	Interfaces []CommInterface
	// System holds the "system" summary block (interface, internet, sms).
	System map[string]string
}

// ParseCommInterfaces decodes a communication/interfaces response.
func ParseCommInterfaces(body []byte) (*CommInterfaces, error) {
	var raw struct {
		Result        string `json:"result"`
		NetworkStatus struct {
			Interfaces []json.RawMessage `json:"interfaces"`
			System     json.RawMessage   `json:"system"`
		} `json:"networkstatus"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decoding communication/interfaces: %w", err)
	}
	if raw.Result != "" && raw.Result != "succeed" {
		return nil, fmt.Errorf("communication/interfaces result %q", raw.Result)
	}
	out := &CommInterfaces{}
	for i, ri := range raw.NetworkStatus.Interfaces {
		f, err := flattenObject(ri)
		if err != nil {
			return nil, fmt.Errorf("communication/interfaces entry %d: %w", i, err)
		}
		out.Interfaces = append(out.Interfaces, CommInterface{Fields: f})
	}
	if len(raw.NetworkStatus.System) > 0 {
		f, err := flattenObject(raw.NetworkStatus.System)
		if err != nil {
			return nil, fmt.Errorf("communication/interfaces system: %w", err)
		}
		out.System = f
	}
	return out, nil
}
