package runner

import (
	"testing"
)

// An older run's passed-tokens.json may list secrets its proxy learned (credential "obtained"): they're read and
// ignored, so one that was a field's name or a command word ("assertions", "terraform") never rewrites a later
// file, and a pass_tokens entry in the same list is still redacted.
func TestOldObtainedEntriesIgnored(t *testing.T) {
	s := &secretStore{creds: map[string]*credRun{}}
	s.addPassed([]byte(`[{"credential":"obtained","field":"bearer","real":"assertions"},`+
		`{"credential":"obtained","field":"bearer","real":"terraform"},`+
		`{"credential":"vendor","field":"token","real":"passed_token_0123456789"}]`), nil)
	red := s.redactor()
	if got := red.String(`{"assertions":[]} terraform destroy`); got != `{"assertions":[]} terraform destroy` {
		t.Errorf("an obtained entry was applied: %s", got)
	}
	if got := red.String("token passed_token_0123456789"); got != "token [redacted vendor/token]" {
		t.Errorf("a passed token: %s", got)
	}
	for _, v := range s.values() {
		if v == "terraform" || v == "assertions" {
			t.Errorf("values() holds an obtained entry %q", v)
		}
	}
}
