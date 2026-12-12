package pvs

import (
	"os"
	"testing"
	"time"
)

func TestParseFloat(t *testing.T) {
	tests := []struct {
		in     string
		want   float64
		wantOK bool
	}{
		{"0", 0, true},
		{"1.80", 1.8, true},
		{" 244.1714 ", 244.1714, true},
		{"-25.56", -25.56, true},
		{"4000000001", 4000000001, true},
		{"0x02", 2, true},
		{"0XfF", 255, true},
		{"", 0, false},
		{"N/A", 0, false},
		{"0xZZ", 0, false},
		{"true", 0, false},
	}
	for _, tt := range tests {
		got, ok := ParseFloat(tt.in)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("ParseFloat(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestParseTime(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Time
		wantErr bool
	}{
		{"2026,12,11,08,10,07", time.Date(2026, 12, 11, 8, 10, 7, 0, time.UTC), false},
		{"2019,05,14,04,06,57", time.Date(2019, 5, 14, 4, 6, 57, 0, time.UTC), false},
		{"2026-12-11T08:10:07Z", time.Time{}, true},
		{"", time.Time{}, true},
	}
	for _, tt := range tests {
		got, err := ParseTime(tt.in)
		if (err != nil) != tt.wantErr || !got.Equal(tt.want) {
			t.Errorf("ParseTime(%q) = %v, %v; want %v, err=%v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestDeviceDataAge(t *testing.T) {
	tests := []struct {
		name   string
		fields map[string]string
		want   time.Duration
		wantOK bool
	}{
		{"fresh", map[string]string{"CURTIME": "2026,06,21,20,00,00", "DATATIME": "2026,06,21,19,59,45"}, 15 * time.Second, true},
		// A wrong device clock does not matter: both times share it.
		{"clock in 1970", map[string]string{"CURTIME": "1970,01,01,00,10,00", "DATATIME": "1970,01,01,00,00,00"}, 10 * time.Minute, true},
		{"no datatime (inverter asleep)", map[string]string{"CURTIME": "2026,06,21,20,00,00"}, 0, false},
		{"garbled", map[string]string{"CURTIME": "x", "DATATIME": "y"}, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Device{Fields: tt.fields}.DataAge()
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("DataAge() = %v, %v; want %v, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestMeterMode(t *testing.T) {
	tests := []struct {
		typ, serial, want string
	}{
		{"PVS5-METER-P", "PVS6M00000000p", "production"},
		{"PVS5-METER-C", "PVS6M00000000c", "consumption"},
		{"pvs5-meter-c", "", "consumption"},
		{"", "PVS6M00000000p", "production"},
		{"", "PVS6M00000000C", "consumption"},
		{"SOMETHING", "X1", "unknown"},
		{"", "", "unknown"},
	}
	for _, tt := range tests {
		d := Device{Fields: map[string]string{"TYPE": tt.typ, "SERIAL": tt.serial}}
		if got := d.MeterMode(); got != tt.want {
			t.Errorf("MeterMode(TYPE=%q, SERIAL=%q) = %q; want %q", tt.typ, tt.serial, got, tt.want)
		}
	}
}

func TestParseDeviceListFixture(t *testing.T) {
	body, err := os.ReadFile("../../testdata/devices_list.json")
	if err != nil {
		t.Fatal(err)
	}
	dl, err := ParseDeviceList(body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(dl.Devices), 6; got != want {
		t.Fatalf("got %d devices, want %d", got, want)
	}
	tests := []struct {
		idx       int
		key, want string
	}{
		{0, "DEVICE_TYPE", DeviceTypeSupervisor},
		{0, "panid", "3000000000"}, // JSON number keeps exact text
		{1, "ISDETAIL", "true"},    // JSON bool
		{1, "slave", "0"},
		{1, "PORT", ""},
		{3, "p_mppt1_kw", "0.2779"},
		{4, "STATE", "error"},
	}
	for _, tt := range tests {
		if got, ok := dl.Devices[tt.idx].Get(tt.key); !ok || got != tt.want {
			t.Errorf("device %d %s = %q (present %v); want %q", tt.idx, tt.key, got, ok, tt.want)
		}
	}
}

func TestParseDeviceListErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"not json", `<html>`},
		{"failed result", `{"result":"failed","devices":[]}`},
		{"device not an object", `{"result":"succeed","devices":[1]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseDeviceList([]byte(tt.body)); err == nil {
				t.Error("expected error")
			}
		})
	}
}
