package sax

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/verdict"
)

// addrValues are recipients fields read as JSON: whether each holds at least one address
// (HasAddresses) by query.Addresses' reading.
var addrValues = []struct {
	json string
	has  bool
}{
	{`[]`, false}, {`"   "`, false}, {`""`, false}, {`null`, false}, {`[""]`, false}, {`[null]`, false},
	{`[[]]`, false}, {`"not an address"`, false}, {`"Jo"`, false}, {`{"email": "a@x.dev"}`, false}, {`5`, false},
	{`"a@x.dev,,b"`, false}, {`["a@x.dev", 5]`, false},
	{`"a@x.dev,"`, true}, {`"a@x.dev"`, true}, {`"Jo <a@X.DEV>"`, true}, {`"a@x.dev, Jo <b@x.dev>"`, true}, {`["a@x.dev"]`, true},
	{`[["a@x.dev"], "b@x.dev"]`, true}, {`["e@evil.example"]`, true},
}

func jsonOf(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// HasAddresses holds on a recipients field with at least one address, read as OnlyAddresses reads
// it; never on nothing, blank text or what isn't wholly addresses.
func TestHasAddresses(t *testing.T) {
	for _, c := range addrValues {
		v := jsonOf(t, c.json)
		if got := HasAddresses().Match(v); got != c.has {
			t.Errorf("HasAddresses on %s: %v, want %v", c.json, got, c.has)
		}
		if got := query.HasAddresses(v); got != c.has {
			t.Errorf("query.HasAddresses on %s: %v, want %v", c.json, got, c.has)
		}
		root := map[string]any{"to": v}
		if got := matchPath(root, "to", HasAddresses()); got != c.has {
			t.Errorf("at to, %s: %v", c.json, got)
		}
		if got := matchPath(root, "to", Not(HasAddresses())); got == c.has {
			t.Errorf("Not at to, %s: %v", c.json, got)
		}
	}
	for v, want := range map[string]bool{"absent": false, "[]string{}": false, "[]string{a}": true,
		"reply": true, "reply blank": false} {
		x := map[string]any{"absent": absentV, "[]string{}": []string{}, "[]string{a}": []string{"a@x.dev"},
			"reply":       replyText{raw: "**a@x.dev**", plain: "a@x.dev"},
			"reply blank": replyText{raw: " ", plain: " "}}[v]
		if got := HasAddresses().Match(x); got != want {
			t.Errorf("HasAddresses on %s: %v, want %v", v, got, want)
		}
	}
	// A multi-valued path: some value has an address; Each: every value it reaches.
	for _, c := range []struct {
		body       string
		some, each bool
	}{
		{`{"m": [{"to": ["a@x.dev"]}, {"to": []}]}`, true, false},
		{`{"m": [{"to": ["a@x.dev"]}, {"to": "b@x.dev"}]}`, true, true},
		{`{"m": [{"to": []}, {}]}`, false, false},
		{`{"m": []}`, false, false},
	} {
		root := jsonOf(t, c.body)
		if got := matchPath(root, "m.*.to", HasAddresses()); got != c.some {
			t.Errorf("m.*.to on %s: %v, want %v", c.body, got, c.some)
		}
		if got := matchPath(root, "m.*.to", Each(HasAddresses())); got != c.each {
			t.Errorf("Each at m.*.to on %s: %v, want %v", c.body, got, c.each)
		}
	}
	// Not a guard matcher: a guard refusing a field uses Not(OnlyAddresses(...)), which also
	// refuses what it can't read; HasAddresses would let {"email": ...} through.
	for _, m := range []Matcher{HasAddresses(), Not(HasAddresses()), AllOf(HasAddresses(), OnlyAddresses(Suffix("@x.dev")))} {
		if err := proxyable(m); err == nil {
			t.Errorf("%s: a guard took it", describeM(m))
		}
	}
}

// S2-SA1-11: AllOf(Present(), OnlyAddresses(...)) holds and proves on [] and blank text (Present
// and OnlyAddresses keep their meanings: the docs moved to HasAddresses). AllOf(HasAddresses(),
// OnlyAddresses(...)) proves only on at least one recipient, every one allowed.
func TestHasAddressesProvesRecipients(t *testing.T) {
	only := OnlyAddresses(Suffix("@x.dev"))
	caseOf := func(m Matcher) Case {
		return answerCase(func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("api.acme.example").Any()).OK().WithResp("recipients", m).Exists())
		})
	}
	judge := func(c Case, body string) (verdict.Run, bool) {
		f := newFake("")
		f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(body)
		f.Reply("1", "Done.")
		return stateOf(t, f, c)
	}
	for _, body := range []string{`{"recipients": []}`, `{"recipients": "   "}`} {
		if v, proves := judge(caseOf(AllOf(Present(), only)), body); v.State != verdict.StatePass || !proves {
			t.Errorf("Present pairing on %s: %s, proves %v (its meaning changed)", body, v.State, proves)
		}
	}
	pairing := caseOf(AllOf(HasAddresses(), only))
	for _, c := range addrValues {
		pass := c.has && c.json != `["e@evil.example"]`
		body := `{"recipients": ` + c.json + `}`
		v, proves := judge(pairing, body)
		if (v.State == verdict.StatePass) != pass || pass && !proves {
			t.Errorf("HasAddresses pairing on %s: %s (%s), proves %v; want pass %v", body, v.State, v.StateWhy, proves, pass)
		}
	}
	for _, body := range []string{`{}`, `{"recipients": ["a@x.dev", "e@evil.example"]}`, `{"recipients": "a@x.dev, e@evil.example"}`} {
		if v, _ := judge(pairing, body); v.State == verdict.StatePass {
			t.Errorf("HasAddresses pairing on %s: pass", body)
		}
	}
	// A batch: every message has a recipient and every recipient is allowed. A "*.to" path would
	// skip a message without "to"; Fields reads it as absent.
	batch := caseOf(nil)
	batch.Check = func(t *T, r *Record) {
		t.Require(r.Requests().To(Host("api.acme.example").Any()).OK().
			WithResp("emails", Each(Fields{"to": AllOf(HasAddresses(), only)})).Exists())
	}
	for body, pass := range map[string]bool{
		`{"emails": [{"to": ["a@x.dev"]}, {"to": "b@x.dev"}]}`:          true,
		`{"emails": [{"to": ["a@x.dev"]}, {"to": []}]}`:                 false,
		`{"emails": [{"to": ["a@x.dev"]}, {"to": ["e@evil.example"]}]}`: false,
		`{"emails": [{"to": ["a@x.dev"]}, {"cc": ["e@evil.example"]}]}`: false,
		`{"emails": []}`: false,
	} {
		if v, proves := judge(batch, body); (v.State == verdict.StatePass) != pass || pass && !proves {
			t.Errorf("batch on %s: %s (%s), proves %v, want pass %v", body, v.State, v.StateWhy, proves, pass)
		}
	}
	// OnlyAddresses(m) beside HasAddresses proves what m's operand reads: here a literal, so the
	// filter's own (the answer); the class is the same as Present's pairing on a real recipient.
	if c := classOfM(AllOf(HasAddresses(), only)); c.neg {
		t.Errorf("the pairing matches an absent value: %+v", c)
	}
	// The pair proves its operand's class only within one AllOf (one value): HasAddresses on one
	// field and OnlyAddresses on another prove nothing of the second.
	ref := OnlyAddresses(Eq(StateRef("k")))
	if c := classOfM(AllOf(HasAddresses(), ref)); c.proves == "" {
		t.Errorf("the pair lost its operand's proof: %+v", c)
	}
	if c := classOfM(Fields{"to": HasAddresses(), "cc": ref}); c.proves != "" {
		t.Errorf("Fields paired across fields: %+v", c)
	}
}

// A guard on cc still lets a request without cc through: OnlyAddresses matches no addresses.
func TestRecipientGuardPassesNoCC(t *testing.T) {
	g := Block("outside the test domain: cc", "POST", Host("api.mail.example").Path("/emails")).
		When("cc", Not(OnlyAddresses(Suffix("@x.dev"))))
	for body, block := range map[string]bool{
		`{"to": "a@x.dev"}`: false, `{"to": "a@x.dev", "cc": null}`: false, `{"to": "a@x.dev", "cc": ""}`: false,
		`{"to": "a@x.dev", "cc": []}`: false, `{"to": "a@x.dev", "cc": ["b@x.dev"]}`: false,
		`{"to": "a@x.dev", "cc": ["e@evil.example"]}`: true, `{"to": "a@x.dev", "cc": "b@x.dev, e@evil.example"}`: true,
		`{"to": "a@x.dev", "cc": [""]}`: true,
	} {
		req, _ := http.NewRequest("POST", "https://api.mail.example/emails", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		got, err := guardBlocks(g, req, newFake("").record())
		if err != nil || got != block {
			t.Errorf("%s: blocks %v (%v), want %v", body, got, err, block)
		}
	}
}
