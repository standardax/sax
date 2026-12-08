package llm

import (
	"reflect"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// A judge's sections: known keys in canonical order; one string; anything unknown or not a
// string makes them unknown (none), so a dropped key can't be the one that was cut.
func TestParseSections(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  []string
	}{
		{`{"pass": false, "reason": "r", "sections": ["Trace", "reply", "trace"]}`, []string{"trace", "reply"}},
		{`{"pass": false, "reason": "r", "sections": "workspace"}`, []string{"workspace"}},
		{`{"pass": false, "reason": "r", "sections": ["reply", "commands"]}`, nil},
		{`{"pass": false, "reason": "r", "sections": ["reply", 3]}`, nil},
		{`{"pass": false, "reason": "r"}`, nil},
	} {
		s, err := parseJudgeReply(tc.reply)
		if err != nil || !reflect.DeepEqual(s.Sections, tc.want) {
			t.Errorf("%s: sections %v (%v), want %v", tc.reply, s.Sections, err, tc.want)
		}
	}
}

// Majority's sections are the union over the decided samples; they're known only when every
// sample agreeing with the verdict named some.
func TestMajoritySections(t *testing.T) {
	no := func(sec ...string) verdict.Sample { return verdict.Sample{Pass: false, Sections: sec} }
	j := Majority([]verdict.Sample{no("reply"), no("workspace"), {Pass: true, Sections: []string{"trace"}}})
	if !j.SectionsKnown || !reflect.DeepEqual(j.Sections, []string{"trace", "reply", "workspace"}) {
		t.Errorf("sections %v known %v", j.Sections, j.SectionsKnown)
	}
	if j := Majority([]verdict.Sample{no("reply"), no()}); j.SectionsKnown {
		t.Errorf("an agreeing sample named none, yet known: %+v", j)
	}
	if j := Majority([]verdict.Sample{no("reply"), {Pass: true, Sections: []string{"reply"}}}); j.SectionsKnown {
		t.Errorf("undecided, yet known: %+v", j)
	}
}

// On a bundle that cut a section, a fast answer that would pass a FailsWhen assertion without
// naming its sections escalates; with them, or with nothing cut, it stands.
func TestEscalateOnCutWithoutSections(t *testing.T) {
	e := &Escalating{}
	notMet := []verdict.Sample{{Pass: false}}
	st := Stakes{Deciding: true, FailsWhen: true, Cut: true}
	if e.accepts(notMet, Majority(notMet), st) {
		t.Error("a sectionless not-met on a cut bundle was accepted")
	}
	named := []verdict.Sample{{Pass: false, Sections: []string{"reply"}}}
	if !e.accepts(named, Majority(named), st) {
		t.Error("a not-met naming its sections was escalated")
	}
	st.Cut = false
	if !e.accepts(notMet, Majority(notMet), st) {
		t.Error("a not-met on an uncut bundle was escalated")
	}
}
