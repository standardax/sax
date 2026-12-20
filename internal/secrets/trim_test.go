package secrets

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestResolvedValuesTrimmed: every source's value comes back without edge whitespace (a Secret
// Manager version made with echo ends in "\n"), interior newlines kept; one that's only whitespace
// is no value. A vendor that echoes a value trimmed would otherwise get past the proxy's shield.
func TestResolvedValuesTrimmed(t *testing.T) {
	ctx := context.Background()
	for _, suffix := range []string{"\n", "\r\n", " ", "\t\n"} {
		registerTestScheme(t, "trimtest", "value-0123456789"+suffix)
		if v, err := NewResolver(fixedSource{"trimtest", "value-0123456789" + suffix}).Get(ctx, "trimtest://a/b"); err != nil || v != "value-0123456789" {
			t.Errorf("suffix %q: got %q, %v", suffix, v, err)
		}
		UnregisterScheme("trimtest")
		t.Setenv("SAX_TRIM_TEST", " value-0123456789"+suffix)
		if v, err := EnvOnly().Get(ctx, "SAX_TRIM_TEST"); err != nil || v != "value-0123456789" {
			t.Errorf("env, suffix %q: got %q, %v", suffix, v, err)
		}
	}
	t.Setenv("SAX_TRIM_TEST", "-----BEGIN KEY-----\nabc\n-----END KEY-----\n")
	if v, _ := EnvOnly().Get(ctx, "SAX_TRIM_TEST"); v != "-----BEGIN KEY-----\nabc\n-----END KEY-----" {
		t.Errorf("multiline: got %q", v)
	}
	t.Setenv("SAX_TRIM_TEST", " \n")
	if v, err := EnvOnly().Get(ctx, "SAX_TRIM_TEST"); err != nil || v != "" {
		t.Errorf("whitespace only: got %q, %v", v, err)
	}

	dir := outsideGit(t)
	path := filepath.Join(dir, "key")
	if err := os.WriteFile(path, []byte("value-0123456789\r\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := NewResolver(File{}).Get(ctx, "file://"+path); err != nil || v != "value-0123456789" {
		t.Errorf("file: got %q, %v", v, err)
	}
	// A write's cached value reads as a fresh read would.
	r := NewResolver(File{})
	ref := "file://" + filepath.Join(dir, "written")
	if err := r.Write(ctx, ref, "value-0123456789\n"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.Get(ctx, ref); v != "value-0123456789" {
		t.Errorf("cached after a write: got %q", v)
	}
}
