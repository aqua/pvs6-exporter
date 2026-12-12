package main

import (
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		check   func(*testing.T, *config)
		wantErr bool
	}{
		{
			name: "defaults",
			check: func(t *testing.T, c *config) {
				if c.interval != 30*time.Second || c.maxStaleness != 90*time.Second {
					t.Errorf("interval %v staleness %v", c.interval, c.maxStaleness)
				}
				if c.listen != ":9110" || c.pvsURL != "https://172.27.153.1" || !c.insecure || !c.unmapped {
					t.Errorf("unexpected defaults %+v", c)
				}
			},
		},
		{
			name: "flags",
			args: []string{"-pvs-poll-interval=1m", "-pvs-serial=ZT000000000000000001", "-pvs-url=http://10.0.0.5", "-collector-unmapped-fields=false"},
			check: func(t *testing.T, c *config) {
				if c.interval != time.Minute || c.maxStaleness != 3*time.Minute || c.serial != "ZT000000000000000001" || c.pvsURL != "http://10.0.0.5" || c.unmapped {
					t.Errorf("got %+v", c)
				}
			},
		},
		{
			name: "env vars",
			env:  map[string]string{"PVS6_EXPORTER_POLL_INTERVAL": "45s", "PVS6_EXPORTER_SERIAL": "ZT000000000000000002", "PVS6_EXPORTER_UNMAPPED_FIELDS": "no"},
			check: func(t *testing.T, c *config) {
				if c.interval != 45*time.Second || c.serial != "ZT000000000000000002" || c.unmapped {
					t.Errorf("got %+v", c)
				}
			},
		},
		{
			name: "flag overrides env",
			args: []string{"-pvs-poll-interval=20s"},
			env:  map[string]string{"PVS6_EXPORTER_POLL_INTERVAL": "45s"},
			check: func(t *testing.T, c *config) {
				if c.interval != 20*time.Second {
					t.Errorf("interval %v", c.interval)
				}
			},
		},
		{
			name: "explicit staleness kept",
			args: []string{"-pvs-max-staleness=10m"},
			check: func(t *testing.T, c *config) {
				if c.maxStaleness != 10*time.Minute {
					t.Errorf("staleness %v", c.maxStaleness)
				}
			},
		},
		{name: "bad env duration", env: map[string]string{"PVS6_EXPORTER_POLL_INTERVAL": "soon"}, wantErr: true},
		{name: "bad env bool", env: map[string]string{"PVS6_EXPORTER_UNMAPPED_FIELDS": "maybe"}, wantErr: true},
		{name: "interval too short", args: []string{"-pvs-poll-interval=1s"}, wantErr: true},
		{name: "serial too short", args: []string{"-pvs-serial=1234"}, wantErr: true},
		{name: "unknown flag", args: []string{"-nope"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"POLL_INTERVAL", "SERIAL", "UNMAPPED_FIELDS", "PVS_URL", "LISTEN_ADDRESS", "MAX_STALENESS", "INSECURE_SKIP_VERIFY"} {
				t.Setenv("PVS6_EXPORTER_"+k, "")
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			c, err := parseFlags(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && tt.check != nil {
				tt.check(t, c)
			}
		})
	}
}
