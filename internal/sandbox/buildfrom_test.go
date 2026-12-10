package sandbox

import "testing"

// BuildFrom names the folder every build happens in until it's restored.
func TestBuildFrom(t *testing.T) {
	if got := buildIn("/suite"); got != "/suite" {
		t.Fatalf("unset: %s", got)
	}
	restore := BuildFrom("/module")
	if got := buildIn("/suite"); got != "/module" {
		t.Errorf("set: %s", got)
	}
	restore()
	if got := buildIn("/suite"); got != "/suite" {
		t.Errorf("restored: %s", got)
	}
}
