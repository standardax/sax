package redact

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// The slot detector runs in a redactor given Slots: at a structured position (At) and in JSON string by string with
// each member's name (JSON), never in free text (String), ValuesOnly or NoSlots, and RuleMatch counts known shapes
// only.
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
	if got := r.String("export GH_TOKEN=" + tok + ";make"); got != "export GH_TOKEN="+tok+";make" {
		t.Errorf("String = %q", got)
	}
	in := `{"token":["` + tok + `"],"password":"ab;cdefgh12","note":"GH_TOKEN=` + tok + `","n":1}`
	want := `{"token":["[redacted slot/token]"],"password":"[redacted slot/password]","note":"GH_TOKEN=` + tok + `","n":1}`
	if got := string(r.JSON([]byte(in))); got != want {
		t.Errorf("JSON:\n got %s\nwant %s", got, want)
	}
	at := detect.Position{Where: detect.Header, Name: "X-Api-Key"}
	if got := r.ValuesOnly().At(tok, at); got != tok {
		t.Errorf("ValuesOnly ran slots: %q", got)
	}
	if got := r.NoSlots().At(tok, at); got != tok {
		t.Errorf("NoSlots ran slots: %q", got)
	}
	if r.RuleMatch(tok) || !r.RuleMatch("gh"+"p_"+strings.Repeat("Ab3Cd5", 6)) {
		t.Error("RuleMatch counts slot candidates, or misses a known shape")
	}
}

// A host-scoped format reads the exchange's host: JSONAt redacts it on its host only and never collapses another
// host's JSON to UnreadJSON; a hostless JSON (a local tool call) and free text lose it everywhere. NoSlots, with
// slots or without, leaves it out (it ran with the host already) and keeps the unscoped and built-in formats.
func TestRedactorHostScopedFormats(t *testing.T) {
	hk := "hk_" + strings.Repeat("Ab3Cd5", 4)
	live := "ak_live_" + strings.Repeat("Ab3Cd5", 2)
	gh := "gh" + "p_" + strings.Repeat("Ab3Cd5", 6)
	reg, err := detect.Compile([]detect.Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.example.test"},
		{Name: "live", Pattern: `ak_live_[A-Za-z0-9]{12}`}})
	if err != nil {
		t.Fatal(err)
	}
	in := []byte(`{"note":"` + hk + `","k":"` + live + `"}`)
	for _, o := range []Options{{Registered: reg}, {Registered: reg, Formats: true, Slots: &detect.Slots{}}} {
		r := New(nil, o)
		if got := string(r.JSONAt(in, "other.example.test")); got != `{"note":"`+hk+`","k":"[redacted format/live]"}` {
			t.Errorf("%+v: JSONAt other host: %s", o, got)
		}
		if got := string(r.JSONAt(in, "hooks.example.test")); got != `{"note":"[redacted format/hook-secret]","k":"[redacted format/live]"}` {
			t.Errorf("%+v: JSONAt its host: %s", o, got)
		}
		if got := string(r.JSON(in)); got != `{"note":"[redacted format/hook-secret]","k":"[redacted format/live]"}` {
			t.Errorf("%+v: hostless JSON: %s", o, got)
		}
		ns := r.NoSlots()
		if got := ns.String(hk + " " + live + " " + gh); o.Formats && got != hk+" [redacted format/live] [redacted format/"+"gh-underscore-token-36]" ||
			!o.Formats && got != hk+" [redacted format/live] "+gh {
			t.Errorf("%+v: NoSlots: %q", o, got)
		}
		if got := r.String(hk); got != "[redacted format/hook-secret]" {
			t.Errorf("%+v: free text: %q", o, got)
		}
	}
	// NoSlots with only scoped formats leaves no rules.
	only, _ := detect.Compile([]detect.Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.example.test"}})
	if New(nil, Options{Registered: only}).NoSlots().HasRules() {
		t.Error("NoSlots kept a scoped format")
	}
}
