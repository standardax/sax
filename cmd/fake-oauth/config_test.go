package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/fakeoauth"
)

// serve reads a config only from a regular file it owns, readable by it alone.
func TestReadConfigOwnerAndMode(t *testing.T) {
	d := t.TempDir()
	good := filepath.Join(d, "good.json")
	if err := os.WriteFile(good, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readConfig(good); err != nil || string(b) != "{}" {
		t.Fatalf("an owner-only config: %q %v", b, err)
	}
	open := filepath.Join(d, "open.json")
	if err := os.WriteFile(open, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(open); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Errorf("a world-readable config: %v", err)
	}
	link := filepath.Join(d, "link.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(link); err == nil {
		t.Error("a symlinked config was read")
	}
	if _, err := readConfig(d); err == nil {
		t.Error("a folder was read")
	}
	if _, err := readConfig(filepath.Join(d, "missing.json")); !os.IsNotExist(err) {
		t.Errorf("a missing config: %v", err)
	}
}

// A config that can't be taken (not JSON, or refused by Configure) is removed all the same: the
// accounts' passwords never stay on disk; a good one is removed only once it's applied.
func TestTakeConfigRemovesTheFile(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "config.json")
	s := fakeoauth.New()
	for _, bad := range []string{`not json`, `{"base_url":"ftp://x","accounts":[{"name":"p","email":"p@x.test","password":"pw"}]}`} {
		if err := os.WriteFile(f, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := takeConfig(s, f); err == nil {
			t.Errorf("%s: taken", bad)
		}
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s: left on disk", bad)
		}
	}
	if err := os.WriteFile(f, []byte(`{"base_url":"http://oauth:8080","accounts":[{"name":"p","email":"p@x.test","password":"pw"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := takeConfig(s, f); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Error("a taken config left on disk")
	}
	if err := takeConfig(s, f); err != nil {
		t.Errorf("no config: %v", err)
	}
}
