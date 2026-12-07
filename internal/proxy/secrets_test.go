package proxy

import (
	"fmt"
	"strings"
	"testing"
)

// Secrets the agent obtained are learned without rebuilding the redactors for each one: a body
// yielding many is one rebuild, when the record's redactor is next asked for, and it redacts every
// one.
func TestLearnRebuildsOnce(t *testing.T) {
	s := newSecrets(nil)
	before := s.rebuilds
	var vals []string
	for i := 0; i < 200; i++ {
		v := fmt.Sprintf("obtained-secret-%04d-xyz", i)
		vals = append(vals, v)
		if ok, fresh := s.learn("api_key", v); !ok || !fresh {
			t.Fatalf("%s not learned", v)
		}
	}
	if s.rebuilds != before {
		t.Fatalf("%d rebuilds while learning", s.rebuilds-before)
	}
	out := s.redactor().String(strings.Join(vals, " "))
	if s.rebuilds != before+1 {
		t.Errorf("%d rebuilds, want 1", s.rebuilds-before)
	}
	for _, v := range vals {
		if strings.Contains(out, v) {
			t.Fatalf("%s not redacted: %.80q", v, out)
		}
	}
	s.redactor()
	if s.rebuilds != before+1 {
		t.Error("rebuilt again with nothing new")
	}
}
