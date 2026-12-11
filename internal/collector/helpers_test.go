package collector

import "testing"

func TestScaled(t *testing.T) {
	tests := []struct {
		v, factor, want float64
	}{
		{0.2674, kilo, 267.4},
		{2812.3057, kilo, 2812305.7},
		{44994.8899, kilo, 44994889.9},
		{-0.55, kilo, -550},
		{73764, kibi, 75534336},
		{18, pct, 0.18},
		{1.23456789, 0, 1.23456789},
		{1.23456789, 1, 1.23456789},
	}
	for _, tt := range tests {
		if got := scaled(tt.v, tt.factor); got != tt.want {
			t.Errorf("scaled(%v, %v) = %v, want %v", tt.v, tt.factor, got, tt.want)
		}
	}
}

func TestNetIfStateVar(t *testing.T) {
	tests := []struct {
		name, iface string
		ok          bool
	}{
		{"/net/sta0/state", "sta0", true},
		{"/net/wwan0/state", "wwan0", true},
		{"/net//state", "", false},
		{"/net/a/b/state", "", false},
		{"/net/sta0/ip", "", false},
		{"/sys/info/state", "", false},
	}
	for _, tt := range tests {
		iface, ok := netIfStateVar(tt.name)
		if iface != tt.iface || ok != tt.ok {
			t.Errorf("netIfStateVar(%q) = %q, %v; want %q, %v", tt.name, iface, ok, tt.iface, tt.ok)
		}
	}
}

func TestSensitiveVar(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"/sys/info/ssid", true},
		{"/sys/info/wpa_key", true},
		{"/net/sta0/PSK", true},
		{"/sys/auth/Token", true},
		{"/sys/x/password", true},
		{"/sys/info/uptime", false},
		{"/sys/info/serialnum", false},
		{"signal", false},
	}
	for _, tt := range tests {
		if got := sensitiveVar(tt.name); got != tt.want {
			t.Errorf("sensitiveVar(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestNumeric(t *testing.T) {
	tests := []struct {
		in     string
		want   float64
		wantOK bool
	}{
		{"true", 1, true},
		{"false", 0, true},
		{"-87", -87, true},
		{"0x10", 16, true},
		{"N/A", 0, false},
		{"", 0, false},
	}
	for _, tt := range tests {
		got, ok := numeric(tt.in)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("numeric(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}
