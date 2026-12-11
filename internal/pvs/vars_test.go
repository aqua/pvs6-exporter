package pvs

import (
	"os"
	"reflect"
	"testing"
)

func TestParseVars(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    Vars
		wantErr bool
	}{
		{
			name: "fmt=obj",
			body: `{ "/sys/info/uptime":"4485.62","/sys/info/model":"PVS6"}`,
			want: Vars{"/sys/info/uptime": "4485.62", "/sys/info/model": "PVS6"},
		},
		{
			name: "values list",
			body: `{"values":[{"name":"/sys/info/sw_rev","value":"2025.10.20.61846"},{"name":"/x/n","value":42}],"count":2}`,
			want: Vars{"/sys/info/sw_rev": "2025.10.20.61846", "/x/n": "42"},
		},
		{
			name: "numeric obj values",
			body: `{"/a":1,"/b":true}`,
			want: Vars{"/a": "1", "/b": "true"},
		},
		{name: "garbage", body: `nope`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseVars([]byte(tt.body))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseCommInterfacesFixture(t *testing.T) {
	body, err := os.ReadFile("../../testdata/communication_interfaces.json")
	if err != nil {
		t.Fatal(err)
	}
	ci, err := ParseCommInterfaces(body)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range ci.Interfaces {
		names = append(names, it.Name())
	}
	if want := []string{"wan", "plc", "sta0", "cell"}; !reflect.DeepEqual(names, want) {
		t.Errorf("interfaces = %v, want %v", names, want)
	}
	if got := ci.Interfaces[3].Fields["signal"]; got != "-87" {
		t.Errorf("cell signal = %q", got)
	}
	if got := ci.System["internet"]; got != "up" {
		t.Errorf("system internet = %q", got)
	}
}
