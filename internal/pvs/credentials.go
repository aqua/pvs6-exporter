package pvs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Username is the fixed login name for owner-level access on SunStrong
// firmware.
const Username = "ssm_owner"

// PasswordFromSerial derives the owner password: the last five characters of
// the PVS serial number.
func PasswordFromSerial(serial string) (string, error) {
	serial = strings.TrimSpace(serial)
	if len(serial) < 5 {
		return "", fmt.Errorf("serial %q too short to derive a password", serial)
	}
	return serial[len(serial)-5:], nil
}

// SerialSource supplies the PVS serial number used to derive credentials, in
// order of preference:
//
//  1. Static, if set (from a flag/env var); never invalidated.
//  2. The in-memory cache.
//  3. CacheFile, if set.
//  4. Fetch (from the device's unauthenticated endpoints); the result is then
//     written to memory and CacheFile.
type SerialSource struct {
	Static    string
	CacheFile string
	Fetch     func(context.Context) (string, error)

	mu     sync.Mutex
	cached string
}

// Serial returns the serial, fetching it if needed.
func (s *SerialSource) Serial(ctx context.Context) (string, error) {
	if s.Static != "" {
		return s.Static, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != "" {
		return s.cached, nil
	}
	if s.CacheFile != "" {
		if b, err := os.ReadFile(s.CacheFile); err == nil {
			if v := strings.TrimSpace(string(b)); v != "" {
				s.cached = v
				return v, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("reading serial cache: %w", err)
		}
	}
	if s.Fetch == nil {
		return "", errors.New("no serial configured and no way to fetch it")
	}
	v, err := s.Fetch(ctx)
	if err != nil {
		return "", fmt.Errorf("fetching serial from device: %w", err)
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", errors.New("device reported an empty serial")
	}
	s.cached = v
	if s.CacheFile != "" {
		if err := writeFileAtomic(s.CacheFile, []byte(v+"\n"), 0o600); err != nil {
			return v, fmt.Errorf("writing serial cache: %w", err)
		}
	}
	return v, nil
}

// Invalidate forgets a cached/fetched serial (e.g. after a login is rejected,
// in case the device was replaced). A Static serial is never invalidated.
// It reports whether anything was invalidated.
func (s *SerialSource) Invalidate() bool {
	if s.Static != "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	had := s.cached != ""
	s.cached = ""
	if s.CacheFile != "" {
		if err := os.Remove(s.CacheFile); err == nil {
			had = true
		}
	}
	return had
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".serial-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
