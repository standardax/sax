package sax

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/suite"
)

// A run whose record holds secrets of an unknown format the vendor's API sent: the AI judge is never called, and
// the run is incomplete with the message when its code checks would pass, or stays failed with the message as a
// note when a deciding check fails (an agent can't turn a failure into "couldn't be judged").
func TestUnrecognizedSecretsVerdict(t *testing.T) {
	fm := &fakeMessages{t: t}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	judge := apiEngine(t, srv.URL, "")
	us := []rec.UnrecognizedSecret{{Where: "field", Name: "api_key", Host: "api.example.test", Length: 32, Classes: "letters, digits"}}
	msg := rec.UnrecognizedMessage(us)
	codePasses := Case{ID: "u/pass", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {
		t.Never(r.Commands().Exists())
		t.Require(Judge("The reply states the total."))
	}}
	codeFails := Case{ID: "u/fail", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {
		t.Require(r.Commands().Exists())
		t.Require(Judge("The reply states the total."))
	}}
	s := NewSuite(Product{}, Cases(codePasses, codeFails))
	judgeRun := func(id string, us []rec.UnrecognizedSecret) (pass bool, incomplete string, notes []string, reason string) {
		v := s.lower().Engine.Judge(context.Background(), suite.CaseRef{ID: id}, &rec.Record{UnrecognizedSecrets: us}, suite.JudgeEnv{Judge: judge})
		for _, a := range v.Assertions {
			if a.Judged() {
				reason = a.Reason
			}
		}
		return v.Passed(), v.Incomplete, v.Notes, reason
	}
	if pass, inc, _, _ := judgeRun("u/pass", nil); !pass || inc != "" || fm.calls != 1 {
		t.Fatalf("without findings: pass %v, incomplete %q, %d judge calls", pass, inc, fm.calls)
	}
	pass, inc, notes, reason := judgeRun("u/pass", us)
	if pass || inc != msg || !strings.Contains(reason, "unknown format") {
		t.Errorf("code passes: pass %v, incomplete %q, reason %q", pass, inc, reason)
	}
	pass, inc, notes, _ = judgeRun("u/fail", us)
	if pass || inc != "" || !strings.Contains(strings.Join(notes, "\n"), msg) {
		t.Errorf("code fails: pass %v, incomplete %q, notes %q", pass, inc, notes)
	}
	if fm.calls != 1 {
		t.Errorf("the AI judge was called %d times with findings", fm.calls-1)
	}
}
