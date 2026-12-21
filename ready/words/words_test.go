package words

import (
	"strings"
	"testing"
)

// TestExactWords pins the words the hosted report shares: they change in both places or neither.
func TestExactWords(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{StageLine(7, 2, 1), "Use, without a key: 7 of 10 agent runs did everything up to the key. 2 got stuck before it. 1 couldn't be told."},
		{Counts(0, 0, 0), "0 of 0 agent runs did everything up to the key. 0 got stuck before it. 0 couldn't be told."},
		{NotTested(), "Whether the calls work: agents had no working key. A test key would check this."},
		{Attempt("ready", nil, "ready up to auth"), "Got to the key"},
		{Attempt("ready", []string{"docs"}, "anything"), "Got to the key"},
		{Attempt("not_ready", nil, "not ready: docs: wrote its request without reading the docs"), "Stuck before the key: docs: wrote its request without reading the docs"},
		{Attempt("not_ready", []string{"docs", "auth wall"}, ""), "Stuck before the key (docs, auth wall)"},
		{Attempt("not_ready", []string{"request"}, "sent no request"), "Stuck before the key (request): sent no request"},
		{Attempt("not_ready", nil, ""), "Stuck before the key"},
		{Attempt("unknown", nil, ""), "Can't tell"},
		{Attempt("unknown", nil, "can't tell: auth wall: no answer"), "Can't tell: auth wall: no answer"},
		{Attempt("not_assessed", nil, "x"), "Can't tell: x"},
		{Attempt("", nil, ""), "Can't tell"},
		{Lower(GotToKey), "got to the key"},
		{Lower("Énd"), "énd"},
		{Lower(""), ""},
		{strings.Join(CheckNames([]string{"docs.read", "auth_wall.wall", "docs.covers_task", "state"}), ","), "docs,auth wall,state"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

// TestNeverAPass: no word for an attempt that got to the key says it passed, works or is ready.
func TestNeverAPass(t *testing.T) {
	for _, s := range []string{GotToKey, Counts(3, 0, 0), RowLabel, StagePrefix} {
		l := strings.ToLower(s)
		for _, bad := range []string{"pass", "works", "ready"} {
			if strings.Contains(l, bad) {
				t.Errorf("%q says %q", s, bad)
			}
		}
	}
}
