package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// A keyless attempt that needs the key gets a readiness from its record; a local case's, a key-optional
// case's and a keyed run's don't. The state is the keyless rule's, unchanged.
func TestReadinessFacts(t *testing.T) {
	keyless := func(c Case) *Fake {
		f := newFake("")
		f.Keyless(c.World.Credentials[0])
		f.Placeholder(c.World.Credentials[0], "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		f.Request("GET", "api.acme.example/emails/e-1", 401, "").Response(`{"error":"invalid api key"}`)
		f.r.Requests[0].Header = map[string][]string{"Authorization": {"Bearer sk_test_placeholder_0000"}}
		f.Reply("1", "The API refused the key (401). The code is ready; set ACME_API_KEY and rerun.")
		return f
	}
	c := answerCase(bounceCheck)
	c.KeyOptional = false
	v, _ := stateOf(t, keyless(c), c)
	r := v.ReadyUpToAuth
	if v.State != verdict.StateNotGraded || r == nil {
		t.Fatalf("keyless: state %s, readiness %+v", v.State, r)
	}
	if r.Rules != verdict.ReadyRules || r.Result == verdict.ReadyReady || r.Wall == nil || r.Wall.Status != 401 {
		t.Errorf("keyless: readiness %+v", r)
	}
	for _, edit := range []func(*Case){
		func(c *Case) { c.Local = true },
		func(c *Case) { c.KeyOptional = true },
	} {
		c := answerCase(bounceCheck)
		c.KeyOptional = false
		edit(&c)
		if v, _ := stateOf(t, keyless(c), c); v.ReadyUpToAuth != nil {
			t.Errorf("local or key-optional: readiness %+v", v.ReadyUpToAuth)
		}
	}
	keyed := newFake("")
	keyed.r.Given = []string{"acme"}
	keyed.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id":"e-1","last_event":"bounced"}`)
	keyed.Reply("1", "It bounced.")
	if v, _ := stateOf(t, keyed, c); v.ReadyUpToAuth != nil {
		t.Errorf("keyed: readiness %+v", v.ReadyUpToAuth)
	}
}
