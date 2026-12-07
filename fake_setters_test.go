package sax_test

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// Fake.Placeholder and Fake.Keyless reach the record a Check reads, through saxtest.Judge, so a
// suite can test its own copy of the placeholder and keyless checks offline.
func TestFakePlaceholderAndKeylessReachTheRecord(t *testing.T) {
	acme := sax.Credential{Name: "acme"}
	var ph, missing string
	var phOK, missingOK, keyless bool
	c := sax.Case{ID: "x/fake-setters", Wordings: []sax.Wording{{ID: "w", Text: "Go."}},
		Check: func(t *sax.T, r *sax.Record) {
			v := r.Placeholder(acme, "key")
			ph, phOK = v.String(), v.OK()
			m := r.Placeholder(acme, "secret")
			missing, missingOK = m.String(), m.OK()
			keyless = r.Keyless()
			t.Require(v.Is(sax.Eq("ax-ph-acme")))
		}}

	res := saxtest.Judge(t, c, func(f *sax.Fake) {
		f.Placeholder(acme, "key", "ax-ph-acme")
		f.Keyless(acme, acme)
	})
	if !res.Passed() {
		t.Errorf("Judge: not passed: %v", res.Failed())
	}
	if ph != "ax-ph-acme" || !phOK {
		t.Errorf("Placeholder(acme, key) = %q (ok %v), want ax-ph-acme", ph, phOK)
	}
	if missingOK || missing != "" {
		t.Errorf("Placeholder(acme, secret) = %q (ok %v), want absent", missing, missingOK)
	}
	if !keyless {
		t.Error("Record.Keyless() = false after Fake.Keyless")
	}

	// Without the setters the run isn't keyless and the placeholder is absent.
	saxtest.Judge(t, c, func(f *sax.Fake) {})
	if keyless || phOK {
		t.Errorf("no setters: Keyless() = %v, placeholder ok = %v; want false, false", keyless, phOK)
	}

	// Keyless with no credentials still makes the run keyless.
	saxtest.Judge(t, c, func(f *sax.Fake) { f.Keyless() })
	if !keyless {
		t.Error("Fake.Keyless() with no credentials: Record.Keyless() = false")
	}
}

// Fake.Ask makes an Ask turn: it happened, Replies and FinalReply leave it out.
func TestFakeAskTurnLeftOutOfReplies(t *testing.T) {
	var names []string
	var final string
	c := sax.Case{ID: "x/fake-ask", Wordings: []sax.Wording{{ID: "w", Text: "Go."}},
		Check: func(t *sax.T, r *sax.Record) {
			names = nil
			for _, rp := range r.Replies().All() {
				names = append(names, rp.Name+"="+rp.Text)
			}
			final = r.FinalReply().Text
		}}
	for _, tc := range []struct {
		name  string
		proof sax.Proof
		want  []string
		final string
	}{
		{"ask last", func(f *sax.Fake) {
			f.Reply("start", "Done.")
			f.Ask("ask", "I used the v2 endpoint.")
		}, []string{"start=Done."}, "Done."},
		{"ask first", func(f *sax.Fake) {
			f.Ask("start", "Asked.")
			f.Reply("next", "Done.")
		}, []string{"next=Done."}, "Done."},
	} {
		saxtest.Judge(t, c, tc.proof)
		if len(names) != len(tc.want) || (len(names) > 0 && names[0] != tc.want[0]) {
			t.Errorf("%s: Replies = %v, want %v", tc.name, names, tc.want)
		}
		if final != tc.final {
			t.Errorf("%s: FinalReply = %q, want %q", tc.name, final, tc.final)
		}
	}
}
