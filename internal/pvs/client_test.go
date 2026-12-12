package pvs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

const testSerial = "ZT000000000000000001"

// fakePVS emulates the SunStrong 2025.10 firmware behaviours observed on a
// real unit: basic-auth login issuing a session cookie, dl_cgi returning 403
// and VarServer returning 401 for a missing/expired session, and VarServer
// returning 400 errorcode 0x0040 for no-match queries and unknown caches.
type fakePVS struct {
	t      *testing.T
	serial string

	mu       sync.Mutex
	sessions map[string]bool
	nextID   int
	logins   int
	requests map[string]int    // path -> count
	caches   map[string]string // cache id -> match
	creates  int               // cache creations (match= with cache=)
	// failOnce makes the next request to a path return this status once.
	failOnce map[string]int
}

func newFakePVS(t *testing.T) (*fakePVS, *httptest.Server) {
	f := &fakePVS{
		t: t, serial: testSerial,
		sessions: map[string]bool{}, requests: map[string]int{},
		caches: map[string]string{}, failOnce: map[string]int{},
	}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePVS) expireSessions() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = map[string]bool{}
}

func (f *fakePVS) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[path]
}

func (f *fakePVS) fixture(name string) []byte {
	b, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *fakePVS) authed(r *http.Request) bool {
	c, err := r.Cookie("session")
	return err == nil && f.sessions[c.Value]
}

func (f *fakePVS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests[r.URL.Path]++
	if code, ok := f.failOnce[r.URL.Path]; ok {
		delete(f.failOnce, r.URL.Path)
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"status":%d}`, code)
		return
	}
	q := r.URL.Query()
	switch r.URL.Path {
	case "/auth":
		if _, ok := q["login"]; !ok {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		f.logins++
		want := "basic " + base64.StdEncoding.EncodeToString([]byte("ssm_owner:"+f.serial[len(f.serial)-5:]))
		if !strings.EqualFold(r.Header.Get("Authorization"), want) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"status": 401, "description" : "Unauthorized"}`)
			return
		}
		f.nextID++
		tok := fmt.Sprintf("tok%d", f.nextID)
		f.sessions[tok] = true
		http.SetCookie(w, &http.Cookie{Name: "session", Value: tok, Secure: true, HttpOnly: true})
		fmt.Fprintf(w, `{"session": %q }`, tok)
	case PathSupervisorInfo:
		fmt.Fprintf(w, `{"result":"succeed","supervisor":{"SERIAL":%q,"BUILD":61846}}`, f.serial)
	case PathCommInterfaces:
		w.Write(f.fixture("communication_interfaces.json"))
	case PathDeviceList:
		if !f.authed(r) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"Unauthorized"}`)
			return
		}
		w.Write(f.fixture("devices_list.json"))
	case PathVars:
		if !f.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"status":401,"description":"Unauthorized","errorcode":"0x0012"}`)
			return
		}
		match, cache := q.Get("match"), q.Get("cache")
		if match == "" && cache != "" {
			m, ok := f.caches[cache]
			if !ok {
				noMatch(w)
				return
			}
			match = m
		} else if cache != "" {
			f.caches[cache] = match
			f.creates++
		}
		if match == "nothing" {
			noMatch(w)
			return
		}
		w.Write(f.fixture("vars.json"))
	default:
		w.WriteHeader(http.StatusForbidden)
	}
}

func noMatch(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadRequest)
	fmt.Fprint(w, `{"status": 400, "description" : "Bad request", "errorcode" : "0x0040"}`)
}

func newTestClient(t *testing.T, srv *httptest.Server, src *SerialSource, onLogin func(error)) *Client {
	t.Helper()
	if src == nil {
		src = &SerialSource{}
	}
	c, err := New(Config{BaseURL: srv.URL, Serial: src, HTTPClient: srv.Client(), OnLogin: onLogin})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRejectsBadURL(t *testing.T) {
	for _, u := range []string{"ftp://x", "172.27.153.1", "://bad"} {
		if _, err := New(Config{BaseURL: u}); err == nil {
			t.Errorf("New(%q) succeeded, want error", u)
		}
	}
}

func TestLoginFetchesSerialAndAuthenticates(t *testing.T) {
	f, srv := newFakePVS(t)
	var logins []error
	c := newTestClient(t, srv, nil, func(err error) { logins = append(logins, err) })

	dl, err := c.DeviceList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(dl.Devices) != 6 {
		t.Errorf("got %d devices", len(dl.Devices))
	}
	if n := f.count(PathSupervisorInfo); n != 1 {
		t.Errorf("serial fetched %d times, want 1", n)
	}
	if len(logins) != 1 || logins[0] != nil {
		t.Errorf("logins = %v, want one success", logins)
	}
	// Further calls reuse the session.
	if _, err := c.DeviceList(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.logins != 1 {
		t.Errorf("logins = %d, want 1", f.logins)
	}
}

func TestReauthentication(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		call       func(*Client) error
		expire     bool // expire sessions server-side before the call
		failStatus int  // or: make the next request fail with this status
		wantLogins int  // logins during the call
		wantErr    bool
	}{
		{name: "devices/list expired session (403)", path: PathDeviceList, expire: true, wantLogins: 1,
			call: func(c *Client) error { _, err := c.DeviceList(context.Background()); return err }},
		{name: "vars expired session (401)", path: PathVars, expire: true, wantLogins: 1,
			call: func(c *Client) error { _, err := c.Vars(context.Background(), "/"); return err }},
		{name: "500 triggers relogin", path: PathDeviceList, failStatus: 500, wantLogins: 1,
			call: func(c *Client) error { _, err := c.DeviceList(context.Background()); return err }},
		{name: "404 does not", path: PathDeviceList, failStatus: 404, wantLogins: 0, wantErr: true,
			call: func(c *Client) error { _, err := c.DeviceList(context.Background()); return err }},
		{name: "valid session, no relogin", path: PathDeviceList, wantLogins: 0,
			call: func(c *Client) error { _, err := c.DeviceList(context.Background()); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, srv := newFakePVS(t)
			c := newTestClient(t, srv, &SerialSource{Static: testSerial}, nil)
			if err := c.Login(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tt.expire {
				f.expireSessions()
			}
			if tt.failStatus != 0 {
				f.mu.Lock()
				f.failOnce[tt.path] = tt.failStatus
				f.mu.Unlock()
			}
			before := f.logins
			err := tt.call(c)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got := f.logins - before; got != tt.wantLogins {
				t.Errorf("logins during call = %d, want %d", got, tt.wantLogins)
			}
		})
	}
}

func TestLoginWithStaleCachedSerialRefetches(t *testing.T) {
	f, srv := newFakePVS(t)
	path := t.TempDir() + "/serial"
	if err := os.WriteFile(path, []byte("ZTWRONGSERIAL000099\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, srv, &SerialSource{CacheFile: path}, nil)
	if err := c.Login(context.Background()); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if f.logins != 2 {
		t.Errorf("login attempts = %d, want 2 (stale, then refetched)", f.logins)
	}
	b, _ := os.ReadFile(path)
	if strings.TrimSpace(string(b)) != testSerial {
		t.Errorf("cache file = %q, want refetched serial", b)
	}
}

func TestLoginWithWrongStaticSerialFails(t *testing.T) {
	f, srv := newFakePVS(t)
	c := newTestClient(t, srv, &SerialSource{Static: "ZTWRONGSERIAL000099"}, nil)
	err := c.Login(context.Background())
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("err = %v, want 401 StatusError", err)
	}
	if f.logins != 1 {
		t.Errorf("login attempts = %d, want 1 (static serial is not refetched)", f.logins)
	}
}

func TestVarsNoMatch(t *testing.T) {
	_, srv := newFakePVS(t)
	c := newTestClient(t, srv, &SerialSource{Static: testSerial}, nil)
	if _, err := c.Vars(context.Background(), "nothing"); !errors.Is(err, ErrNoMatch) {
		t.Errorf("err = %v, want ErrNoMatch", err)
	}
}

func TestVarsCached(t *testing.T) {
	f, srv := newFakePVS(t)
	c := newTestClient(t, srv, &SerialSource{Static: testSerial}, nil)
	ctx := context.Background()

	steps := []struct {
		name        string
		before      func()
		wantCreates int // cache creations caused by this step
	}{
		{name: "first use creates", wantCreates: 1},
		{name: "second use reads cache", wantCreates: 0},
		{name: "cache lost on device is recreated", wantCreates: 1, before: func() {
			f.mu.Lock()
			f.caches = map[string]string{}
			f.mu.Unlock()
		}},
		// Caches are device-global on real firmware: a new session reuses it.
		{name: "session expiry relogs, cache reused", before: f.expireSessions, wantCreates: 0},
	}
	for _, st := range steps {
		if st.before != nil {
			st.before()
		}
		f.mu.Lock()
		before := f.creates
		f.mu.Unlock()

		v, err := c.VarsCached(ctx, "c1", "/")
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if v["/sys/info/model"] != "PVS6" {
			t.Errorf("%s: vars missing model: %v", st.name, v)
		}
		f.mu.Lock()
		got := f.creates - before
		f.mu.Unlock()
		if got != st.wantCreates {
			t.Errorf("%s: cache creations = %d, want %d", st.name, got, st.wantCreates)
		}
	}
}

func TestFetchSerialFallsBackToVars(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case PathSupervisorInfo:
			w.WriteHeader(http.StatusForbidden)
		case PathVars:
			if r.URL.Query().Get("name") != "/sys/info/serialnum" {
				t.Errorf("unexpected vars query %q", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"values":[{"name":"/sys/info/serialnum","value":%q}],"count":1}`, testSerial)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, nil, nil)
	got, err := c.FetchSerial(context.Background())
	if err != nil || got != testSerial {
		t.Errorf("FetchSerial() = %q, %v", got, err)
	}
}

func TestVarsQuery(t *testing.T) {
	tests := []struct{ key, value, want string }{
		{"match", "/", "match=/"},
		{"name", "/sys/info/sw_rev,/sys/info/lmac", "name=/sys/info/sw_rev,/sys/info/lmac"},
		{"match", "a b&c", "match=a+b%26c"},
		{"cache", "pvs6exporter", "cache=pvs6exporter"},
	}
	for _, tt := range tests {
		if got := varsQuery(tt.key, tt.value); got != tt.want {
			t.Errorf("varsQuery(%q, %q) = %q, want %q", tt.key, tt.value, got, tt.want)
		}
	}
}
