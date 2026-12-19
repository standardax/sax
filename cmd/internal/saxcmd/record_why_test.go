package saxcmd

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A reference whose own script failed says so (with the runner's redacted tail), not "void (infra/record) … its facts
// don't hold"; another void keeps the old wording.
func TestReferenceWhyOwnFailure(t *testing.T) {
	r := &rec.Record{}
	why := referenceWhy(verdict.Run{State: verdict.StateVoid,
		StateWhy: "void (infra/record): turn start: the reference script start.sh exited 5\n--- stderr (end) ---\ncurl: (22) 400"}, r, nil)
	if !strings.HasPrefix(why, "the reference itself failed, not the test") || !strings.Contains(why, "start.sh exited 5") ||
		strings.Contains(why, "infra/record") || strings.Contains(why, "facts don't hold") {
		t.Errorf("%q", why)
	}
	why = referenceWhy(verdict.Run{State: verdict.StateVoid, StateWhy: "void (infra/record): the run's files couldn't be saved"}, r, nil)
	if !strings.Contains(why, "the reference settled void") {
		t.Errorf("another void: %q", why)
	}
}

// A deciding request fact that failed on the reference and counts only keyed requests says so, with key: false;
// a never check, or a fact without the binding, adds nothing.
func TestReferenceWhyKeyBinding(t *testing.T) {
	keyed := verdict.Assertion{Kind: "require", Applied: true, Name: "the agent called POST /shipping-options/ and the answer matched",
		Description: `requests POST api.print.example/shipping-options/ using the credential "print" answered 2xx`}
	run := func(as ...verdict.Assertion) string {
		return referenceWhy(verdict.Run{State: verdict.StateFail, StateWhy: "a deciding check failed", Assertions: as}, &rec.Record{}, nil)
	}
	if why := run(keyed); !strings.Contains(why, "counts only requests made with the agent's key") || !strings.Contains(why, "key: false") {
		t.Errorf("keyed: %q", why)
	}
	never := keyed
	never.Kind = "never"
	unkeyed := keyed
	unkeyed.Description = "requests POST api.print.example/shipping-options/ answered 2xx"
	for _, a := range []verdict.Assertion{never, unkeyed} {
		if why := run(a); strings.Contains(why, "key: false") {
			t.Errorf("%s %q: %q", a.Kind, a.Description, why)
		}
	}
}

// keyHint reads the key binding from a check's description: the suite's own wording of a request filter bound to a
// credential must keep saying "using the credential ".
func TestKeyBindingWording(t *testing.T) {
	d := sax.Requests{}.Using(sax.Credential{Name: "print"}).Describe()
	if !strings.Contains(d, "using the credential ") {
		t.Errorf("a request filter bound to a credential reads %q: keyHint looks for \"using the credential \"", d)
	}
}
