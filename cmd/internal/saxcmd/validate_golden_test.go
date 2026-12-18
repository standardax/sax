package saxcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Validate's every message, in order, for a vendor.json with problems in nearly every field: the
// text sax-check prints for a bad config (testdata/validate-errors.golden; -update rewrites it).
func TestValidateMessagesUnchanged(t *testing.T) {
	path := filepath.Join("testdata", "vendor-broken.json")
	_, err := LoadConfig(path)
	if err == nil {
		t.Fatal("a broken config loaded")
	}
	got := strings.TrimPrefix(err.Error(), path+": ")
	golden := filepath.Join("testdata", "validate-errors.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(got+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if got+"\n" != string(want) {
		t.Errorf("Validate's messages changed:\n%s\nwant:\n%s", got, want)
	}
}
