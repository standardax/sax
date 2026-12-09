package redact

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// The slot detector runs in a redactor given Slots: at a position (At), in free text (String), and in JSON string by
// string with each member's name (JSON), never in ValuesOnly or NoSlots, and RuleMatch counts known shapes only.
func TestRedactorSlots(t *testing.T) {
	tok := "Ab3Cd5Ef7Gh9Jk2Lm4Np"
	ph := "placeholder-" + strings.Repeat("0", 12)
	slots := &detect.Slots{}
	r := New(nil, Options{Formats: true, Slots: slots, Keep: []string{ph}})
	if slots.Keep != nil {
		t.Error("New changed the Slots it was given")
	}
	if got := r.At("Bearer "+tok, detect.Position{Where: detect.Header, Name: "Authorization", Host: "api.example.test"}); got != "Bearer [redacted slot/authorization]" {
		t.Errorf("At = %q", got)
	}
	if got := r.At("Bearer "+ph, detect.Position{Where: detect.Header, Name: "Authorization"}); got != "Bearer "+ph {
		t.Errorf("a placeholder was redacted: %q", got)
	}
	if got := r.String("export GH_TOKEN=" + tok + ";make"); got != "export GH_TOKEN=[redacted slot/gh_token];make" {
		t.Errorf("String = %q", got)
	}
	in := `{"token":["` + tok + `"],"password":"ab;cdefgh12","note":"GH_TOKEN=` + tok + `","n":1}`
	want := `{"token":["[redacted slot/token]"],"password":"[redacted slot/password]","note":"GH_TOKEN=[redacted slot/gh_token]","n":1}`
	if got := string(r.JSON([]byte(in))); got != want {
		t.Errorf("JSON:\n got %s\nwant %s", got, want)
	}
	if got := r.ValuesOnly().String("GH_TOKEN=" + tok); got != "GH_TOKEN="+tok {
		t.Errorf("ValuesOnly ran slots: %q", got)
	}
	if got := r.NoSlots().String("GH_TOKEN=" + tok); got != "GH_TOKEN="+tok {
		t.Errorf("NoSlots ran slots: %q", got)
	}
	if r.RuleMatch("GH_TOKEN="+tok) || !r.RuleMatch("gh"+"p_"+strings.Repeat("Ab3Cd5", 6)) {
		t.Error("RuleMatch counts slot candidates, or misses a known shape")
	}
}
