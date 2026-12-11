// Package pvs is a client for the local API of a SunPower/SunStrong PVS6
// supervisor running post-2025.06 SunStrong firmware (VarServer + authenticated
// dl_cgi). See docs/PVS6-API.md for the protocol.
package pvs

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Paths of the endpoints used.
const (
	PathLogin          = "/auth?login"
	PathDeviceList     = "/cgi-bin/dl_cgi/devices/list"
	PathSupervisorInfo = "/cgi-bin/dl_cgi/supervisor/info"
	PathCommInterfaces = "/cgi-bin/dl_cgi/communication/interfaces"
	PathVars           = "/vars"
)

// maxBody bounds response sizes read from the device.
const maxBody = 8 << 20

// StatusError is returned for a non-2xx response.
type StatusError struct {
	Path string
	Code int
	Body string
}

func (e *StatusError) Error() string {
	b := e.Body
	if len(b) > 200 {
		b = b[:200] + "…"
	}
	return fmt.Sprintf("%s: HTTP %d: %s", e.Path, e.Code, strings.TrimSpace(b))
}

// ErrNoMatch is returned by VarServer queries that match no variables (the
// device answers 400 {"errorcode":"0x0040"}).
var ErrNoMatch = errors.New("vars: no matching variables")

// isAuthFailure reports whether a status means "session missing/expired".
// VarServer returns 401 (errorcode 0x0012); dl_cgi returns 403; the reference
// client also re-authenticates on 500.
func isAuthFailure(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusInternalServerError
}

// Config configures a Client.
type Config struct {
	// BaseURL is the PVS address, e.g. "https://172.27.153.1".
	BaseURL string
	// Serial supplies the serial number from which the password is derived.
	Serial *SerialSource
	// HTTPClient overrides the HTTP client (tests). If nil, one is built with
	// Timeout and InsecureSkipVerify.
	HTTPClient *http.Client
	// Timeout is the per-request timeout for the default HTTP client.
	Timeout time.Duration
	// InsecureSkipVerify disables TLS verification; the PVS uses a
	// self-signed certificate (CN=pvs.local).
	InsecureSkipVerify bool
	// OnLogin, if set, is called after every login attempt.
	OnLogin func(err error)
}

// Client talks to one PVS. It is safe for concurrent use, though callers
// should serialize polling to be gentle on the device.
type Client struct {
	base    *url.URL
	http    *http.Client
	serial  *SerialSource
	onLogin func(error)

	mu         sync.Mutex
	session    string
	varsCaches map[string]bool // cache ids known to exist on the device
}

// New builds a Client.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parsing PVS URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("PVS URL %q: scheme must be http or https", cfg.BaseURL)
	}
	hc := cfg.HTTPClient
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // self-signed device cert
		tr.MaxIdleConnsPerHost = 1
		hc = &http.Client{Transport: tr, Timeout: cfg.Timeout}
	}
	c := &Client{
		base:       u,
		http:       hc,
		serial:     cfg.Serial,
		onLogin:    cfg.OnLogin,
		varsCaches: map[string]bool{},
	}
	if c.serial == nil {
		c.serial = &SerialSource{}
	}
	if c.serial.Fetch == nil {
		c.serial.Fetch = c.FetchSerial
	}
	return c, nil
}

// get performs one GET and returns the body, or a *StatusError for non-2xx.
func (c *Client) get(ctx context.Context, pathQuery string, hdr http.Header) ([]byte, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+pathQuery, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, resp, fmt.Errorf("%s: reading body: %w", pathOnly(pathQuery), err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return body, resp, &StatusError{Path: pathOnly(pathQuery), Code: resp.StatusCode, Body: string(body)}
	}
	return body, resp, nil
}

func pathOnly(pq string) string {
	if i := strings.IndexByte(pq, '?'); i >= 0 {
		return pq[:i]
	}
	return pq
}

// Login authenticates and stores the session. It is called automatically by
// authenticated requests; calling it explicitly is optional.
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loginLocked(ctx)
}

func (c *Client) loginLocked(ctx context.Context) error {
	err := c.tryLogin(ctx)
	var se *StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) && c.serial.Invalidate() {
		// The cached serial may be stale (device swapped); refetch once.
		err = c.tryLogin(ctx)
	}
	if c.onLogin != nil {
		c.onLogin(err)
	}
	return err
}

func (c *Client) tryLogin(ctx context.Context) error {
	c.session = ""
	serial, err := c.serial.Serial(ctx)
	if err != nil && serial == "" {
		return err
	}
	pw, err := PasswordFromSerial(serial)
	if err != nil {
		return err
	}
	cred := base64.StdEncoding.EncodeToString([]byte(Username + ":" + pw))
	// Lowercase "basic" matches the reference client; schemes are
	// case-insensitive anyway.
	body, resp, err := c.get(ctx, PathLogin, http.Header{"Authorization": {"basic " + cred}})
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == "session" && ck.Value != "" {
			c.session = ck.Value
			return nil
		}
	}
	var lr struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(body, &lr) == nil && lr.Session != "" {
		c.session = lr.Session
		return nil
	}
	return errors.New("login: response carried no session")
}

// authedGet performs a GET with the session cookie, logging in first if needed
// and once more if the session was rejected.
func (c *Client) authedGet(ctx context.Context, pathQuery string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == "" {
		if err := c.loginLocked(ctx); err != nil {
			return nil, err
		}
	}
	body, err := c.getWithSession(ctx, pathQuery)
	var se *StatusError
	if errors.As(err, &se) && isAuthFailure(se.Code) {
		if lerr := c.loginLocked(ctx); lerr != nil {
			return nil, lerr
		}
		body, err = c.getWithSession(ctx, pathQuery)
	}
	return body, err
}

func (c *Client) getWithSession(ctx context.Context, pathQuery string) ([]byte, error) {
	body, _, err := c.get(ctx, pathQuery, http.Header{"Cookie": {"session=" + c.session}})
	return body, err
}

// DeviceList fetches GET /cgi-bin/dl_cgi/devices/list (authenticated).
func (c *Client) DeviceList(ctx context.Context) (*DeviceList, error) {
	body, err := c.authedGet(ctx, PathDeviceList)
	if err != nil {
		return nil, err
	}
	return ParseDeviceList(body)
}

// CommInterfaces fetches communication/interfaces (unauthenticated).
func (c *Client) CommInterfaces(ctx context.Context) (*CommInterfaces, error) {
	body, _, err := c.get(ctx, PathCommInterfaces, nil)
	if err != nil {
		return nil, err
	}
	return ParseCommInterfaces(body)
}

// SupervisorInfo fetches supervisor/info (unauthenticated) and returns the
// "supervisor" object's fields.
func (c *Client) SupervisorInfo(ctx context.Context) (map[string]string, error) {
	body, _, err := c.get(ctx, PathSupervisorInfo, nil)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Supervisor json.RawMessage `json:"supervisor"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decoding supervisor/info: %w", err)
	}
	if len(raw.Supervisor) == 0 {
		return nil, errors.New("supervisor/info: no supervisor object")
	}
	return flattenObject(raw.Supervisor)
}

// FetchSerial reads the serial number from the device's unauthenticated
// endpoints: supervisor/info, falling back to /vars?match=info.
func (c *Client) FetchSerial(ctx context.Context) (string, error) {
	info, err1 := c.SupervisorInfo(ctx)
	if err1 == nil && info["SERIAL"] != "" {
		return info["SERIAL"], nil
	}
	body, _, err2 := c.get(ctx, PathVars+"?"+varsQuery("name", "/sys/info/serialnum"), nil)
	if err2 == nil {
		if v, err := ParseVars(body); err == nil && v["/sys/info/serialnum"] != "" {
			return v["/sys/info/serialnum"], nil
		}
	}
	return "", fmt.Errorf("serial not found (supervisor/info: %v; vars: %v)", err1, err2)
}

// Vars runs an uncached VarServer match query (fmt=obj).
func (c *Client) Vars(ctx context.Context, match string) (Vars, error) {
	return c.varsGet(ctx, varsQuery("match", match)+"&fmt=obj")
}

// VarsCached reads a VarServer named cache, creating it from match on first
// use or whenever the device no longer knows it. Caches are device-global
// (they outlive the session that created them) but are lost on reboot.
func (c *Client) VarsCached(ctx context.Context, cacheID, match string) (Vars, error) {
	c.mu.Lock()
	ready := c.varsCaches[cacheID]
	c.mu.Unlock()
	cacheQ := "fmt=obj&" + varsQuery("cache", cacheID)
	if ready {
		v, err := c.varsGet(ctx, cacheQ)
		var se *StatusError
		if err == nil {
			return v, nil
		}
		if !errors.Is(err, ErrNoMatch) && !(errors.As(err, &se) && se.Code == http.StatusBadRequest) {
			return nil, err
		}
		// Fall through and recreate the cache.
	}
	v, err := c.varsGet(ctx, varsQuery("match", match)+"&"+cacheQ)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.varsCaches[cacheID] = true
	c.mu.Unlock()
	return v, nil
}

func (c *Client) varsGet(ctx context.Context, query string) (Vars, error) {
	body, err := c.authedGet(ctx, PathVars+"?"+query)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusBadRequest && strings.Contains(se.Body, "0x0040") {
		return nil, ErrNoMatch
	}
	if err != nil {
		return nil, err
	}
	return ParseVars(body)
}

// varsQuery encodes key=value, leaving '/' and ',' literal as the VarServer
// expects var paths and lists.
func varsQuery(key, value string) string {
	esc := url.QueryEscape(value)
	esc = strings.NewReplacer("%2F", "/", "%2C", ",").Replace(esc)
	return key + "=" + esc
}
