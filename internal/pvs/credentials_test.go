package pvs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPasswordFromSerial(t *testing.T) {
	tests := []struct {
		serial, want string
		wantErr      bool
	}{
		{"ZT000000000000000001", "00001", false},
		{"  ZT01234567890ABCDE \n", "ABCDE", false},
		{"12345", "12345", false},
		{"1234", "", true},
		{"", "", true},
	}
	for _, tt := range tests {
		got, err := PasswordFromSerial(tt.serial)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("PasswordFromSerial(%q) = %q, %v; want %q, err=%v", tt.serial, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestSerialSource(t *testing.T) {
	const (
		fetched = "ZTFETCHED0000000001"
		cached  = "ZTCACHED00000000001"
	)
	tests := []struct {
		name       string
		static     string
		cacheFile  string // "" = no cache file; "missing" or "present"
		fetchErr   error
		want       string
		wantErr    bool
		wantFetch  int
		wantCached string // cache-file content afterwards ("" = absent)
	}{
		{name: "static wins, no fetch", static: "ZTSTATIC00000000001", cacheFile: "present", want: "ZTSTATIC00000000001", wantCached: cached + "\n"},
		{name: "cache file used", cacheFile: "present", want: cached, wantCached: cached + "\n"},
		{name: "fetch and write cache", cacheFile: "missing", want: fetched, wantFetch: 1, wantCached: fetched + "\n"},
		{name: "fetch without cache file", want: fetched, wantFetch: 1},
		{name: "fetch error", cacheFile: "missing", fetchErr: errors.New("boom"), wantErr: true, wantFetch: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := ""
			if tt.cacheFile != "" {
				path = filepath.Join(t.TempDir(), "sub", "serial")
				if tt.cacheFile == "present" {
					if err := writeFileAtomic(path, []byte(cached+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			fetches := 0
			src := &SerialSource{Static: tt.static, CacheFile: path, Fetch: func(context.Context) (string, error) {
				fetches++
				return fetched, tt.fetchErr
			}}
			// Call twice: the second must be served from memory.
			for range 2 {
				got, err := src.Serial(context.Background())
				if (err != nil) != tt.wantErr || (!tt.wantErr && got != tt.want) {
					t.Fatalf("Serial() = %q, %v; want %q, err=%v", got, err, tt.want, tt.wantErr)
				}
				if tt.wantErr {
					break
				}
			}
			if fetches != tt.wantFetch {
				t.Errorf("fetches = %d, want %d", fetches, tt.wantFetch)
			}
			if path == "" {
				return
			}
			b, err := os.ReadFile(path)
			if got := string(b); (err == nil) != (tt.wantCached != "") || got != tt.wantCached {
				t.Errorf("cache file = %q (err %v), want %q", got, err, tt.wantCached)
			}
			if err == nil {
				if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
					t.Errorf("cache file mode = %v, want 0600", fi.Mode().Perm())
				}
			}
		})
	}
}

func TestSerialSourceInvalidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial")
	serials := []string{"ZTOLD00000000000001", "ZTNEW00000000000002"}
	n := 0
	src := &SerialSource{CacheFile: path, Fetch: func(context.Context) (string, error) {
		n++
		return serials[n-1], nil
	}}
	ctx := context.Background()
	if s, _ := src.Serial(ctx); s != serials[0] {
		t.Fatalf("first serial %q", s)
	}
	if !src.Invalidate() {
		t.Error("Invalidate() = false, want true")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cache file still present after Invalidate: %v", err)
	}
	if s, _ := src.Serial(ctx); s != serials[1] {
		t.Errorf("after invalidate serial %q", s)
	}
	static := &SerialSource{Static: "ZTSTATIC00000000001"}
	if static.Invalidate() {
		t.Error("static Invalidate() = true, want false")
	}
}
