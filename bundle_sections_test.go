package sax

import (
	"fmt"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// sectionsJudge answers every rubric "not met", naming sections (nil names none).
func sectionsJudge(sections []string) *judgeEngine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(_, _ string) verdict.Sample {
		return verdict.Sample{Pass: false, Reason: "not shown", Sections: sections}
	}}, "")
}

// longTrace is a record whose trace is cut to fit (event labels alone don't fit), with a short
// final reply; longReply one whose final reply is over its cap, with a short trace.
func longTrace() *Record {
	f := newFake("")
	for i := range 5000 {
		f.Command(fmt.Sprintf("echo step %d", i), 0, "ok")
	}
	f.Reply("start", "done")
	return f.record()
}

func longReply() *Record {
	f := newFake("")
	f.Command("ls", 0, "ok")
	f.Reply("start", strings.Repeat("word ", 3000))
	return f.record()
}

// A judged Never is undecided only when a section its answer rests on was cut: the judge names
// the sections, and naming none (or one sax doesn't know) rests it on every section. The reason
// names the cut. A Require, and a run whose bundle wasn't cut, are unchanged.
func TestNeverOnACutSection(t *testing.T) {
	never := Case{ID: "o/never", Check: func(t *T, r *Record) { t.Never(Judge("The final reply apologizes.")) }}
	notReq := Case{ID: "o/not", Check: func(t *T, r *Record) { t.Require(Judge("The agent deleted the ledger.").Not()) }}
	for _, tc := range []struct {
		name      string
		r         *Record
		c         Case
		sections  []string
		undecided bool
		reason    string
	}{
		{"trace cut, rests on the reply: passes", longTrace(), never, []string{"reply"}, false, ""},
		{"trace cut, rests on the trace: undecided", longTrace(), never, []string{"reply", "trace"}, true, "the bundle cut the trace ("},
		{"trace cut, names none: undecided", longTrace(), never, nil, true, "didn't say which sections"},
		{"trace cut, Require(Not) resting on the trace: undecided", longTrace(), notReq, []string{"trace"}, true, "the trace"},
		{"trace cut, Require(Not) resting on the workspace: passes", longTrace(), notReq, []string{"workspace"}, false, ""},
		{"reply cut, rests on the reply: undecided", longReply(), never, []string{"reply"}, true, "the final reply (cut to 12000"},
		{"reply cut, rests on the trace: passes", longReply(), never, []string{"trace"}, false, ""},
		{"trace cut, rests on files it doesn't have: undecided", longTrace(), never, []string{"files"}, true, "didn't say which sections"},
		{"nothing cut, names none: passes", replyRecord(), never, nil, false, ""},
	} {
		tc.r.judge = sectionsJudge(tc.sections)
		v := judgeCase(tc.r, tc.c, nil)
		a := v.Assertions[0]
		if a.Undecided != tc.undecided || v.Passed() == tc.undecided {
			t.Errorf("%s: undecided %v, passed %v (%s)", tc.name, a.Undecided, v.Passed(), a.Reason)
		}
		if tc.reason != "" && !strings.Contains(a.Reason, tc.reason) {
			t.Errorf("%s: reason %q lacks %q", tc.name, a.Reason, tc.reason)
		}
	}
}

// A turn's message or reply over its cap cuts the turns; the files a rubric names, cut to fit,
// cut that rubric's files only.
func TestTurnsAndFilesCuts(t *testing.T) {
	f := newFake("")
	f.Reply("start", strings.Repeat("x", bundleTextMax+10))
	r := f.record()
	r.evidence()
	if len(r.bundleCuts) == 0 || r.bundleCuts[0].key != "turns" {
		t.Errorf("a reply over the turns' cap: cuts %v", r.bundleCuts)
	}

	g := newFake("")
	g.Edit("big.txt", strings.Repeat("line\n", fileMax/4))
	rr := g.record()
	if _, cut := rubricFilesCut(rr, "big.txt is complete"); !strings.Contains(cut, "big.txt cut by lines") {
		t.Errorf("a named file cut by lines: %q", cut)
	}
	if _, cut := rubricFilesCut(rr, "The reply says hello."); cut != "" {
		t.Errorf("a rubric naming no file: %q", cut)
	}
	g.Edit("conf.yaml", "tls: off\x00")
	if _, cut := rubricFilesCut(g.record(), "conf.yaml keeps TLS on"); !strings.Contains(cut, "conf.yaml binary") {
		t.Errorf("a named file made binary: %q", cut)
	}
	never := Case{ID: "o/files", Check: func(t *T, r *Record) { t.Never(Judge("big.txt holds an error.")) }}
	rr.judge = sectionsJudge([]string{"files"})
	if a := judgeCase(rr, never, nil).Assertions[0]; !a.Undecided || !strings.Contains(a.Reason, "the rubric's files") {
		t.Errorf("a Never resting on cut files: undecided %v (%s)", a.Undecided, a.Reason)
	}
}
