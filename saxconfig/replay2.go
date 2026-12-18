package saxconfig

// Replay format 2: a recorded run imported with everything grading reads of a version-2 case (the
// run's token, the exercise, verify reads, the evidence judge's samples) and the state the live
// run settled. A test of such a sample checks parity: graded offline, it must settle as the live
// run did, and a judged criteria whose text or protocol changed is stale, never passed.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// The replay formats a record file may say it is in ("format"): 1 (or none) is a test record;
// 2 adds what a version-2 case grades and the live run's settled state.
const (
	replayV1 = 1
	replayV2 = 2
)

type importedExercise struct {
	Ran      bool                     `json:"ran"`
	Failed   string                   `json:"failed,omitempty"`
	Void     string                   `json:"void,omitempty"`
	Start    float64                  `json:"start"`
	End      float64                  `json:"end"`
	Requests []importedExerciseReq    `json:"requests,omitempty"`
	Answers  []importedExerciseAnswer `json:"answers,omitempty"`
}

type importedExerciseReq struct {
	Phase    string   `json:"phase"`
	Method   string   `json:"method"`
	URL      string   `json:"url"`
	Status   int      `json:"status"`
	Body     string   `json:"body,omitempty"`
	Response string   `json:"response,omitempty"`
	Using    []string `json:"using,omitempty"`
	At       float64  `json:"at"`
}

type importedExerciseAnswer struct {
	ID       string `json:"id"`
	Method   string `json:"method"`
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Response string `json:"response,omitempty"`
}

type importedVerifyRead struct {
	Phase    string  `json:"phase"`
	At       float64 `json:"at"`
	URL      string  `json:"url"`
	Status   int     `json:"status"`
	Response string  `json:"response,omitempty"`
}

type importedSettled struct {
	State string `json:"state"`
}

type importedJudged struct {
	Criteria string                `json:"criteria"`
	Protocol string                `json:"protocol"`
	Samples  []importedJudgeSample `json:"samples"`
}

type importedJudgeSample struct {
	Pass      bool     `json:"pass"`
	Undecided bool     `json:"undecided,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Evidence  []string `json:"evidence,omitempty"`
}

// importedV2 is what format 2 adds to an import.
type importedV2 struct {
	Format   int                             `json:"format"`
	RunToken string                          `json:"run_token,omitempty"`
	Exercise *importedExercise               `json:"exercise,omitempty"`
	Verify   map[string][]importedVerifyRead `json:"verify,omitempty"`
	Settled  *importedSettled                `json:"settled,omitempty"`
	Judged   []importedJudged                `json:"judged,omitempty"`
}

// importV2 is format 2's part of r's import: the run's token, the exercise, verify reads, and,
// from the run's verdict.json in runDir, the settled state and the evidence judge's samples. The
// texts are scrubbed as the rest of the import is (text).
func importV2(r *rec.Record, runDir string, sc importScrub, text func(string) string) (importedV2, error) {
	out := importedV2{Format: replayV2, RunToken: r.RunToken}
	if e := r.Exercise; e != nil {
		ie := &importedExercise{Ran: e.Ran, Failed: text(e.Failed), Void: text(e.Void), Start: e.Start.Seconds(), End: e.End.Seconds()}
		for _, q := range e.Requests {
			iq := importedExerciseReq{Phase: q.Phase, Method: q.Method, URL: text(sc.url(q.URL)), Status: q.Status, At: q.At.Seconds(),
				Body: text(sc.body(q.Body, headerOf(q.Header, "Content-Type"))), Response: text(sc.body(q.RespBody, headerOf(q.RespHeader, "Content-Type")))}
			for _, u := range q.Using {
				iq.Using = append(iq.Using, sc.renamed(u))
			}
			ie.Requests = append(ie.Requests, iq)
		}
		for _, a := range e.Answers {
			ie.Answers = append(ie.Answers, importedExerciseAnswer{ID: a.ID, Method: a.Method, URL: text(sc.url(a.URL)), Status: a.Status,
				Response: text(sc.body(a.RespBody, headerOf(a.RespHeader, "Content-Type")))})
		}
		out.Exercise = ie
	}
	for name, qs := range r.Verify {
		if out.Verify == nil {
			out.Verify = map[string][]importedVerifyRead{}
		}
		for _, q := range qs {
			out.Verify[name] = append(out.Verify[name], importedVerifyRead{Phase: q.Phase, At: q.At.Seconds(), URL: text(sc.url(q.URL)), Status: q.Status,
				Response: text(sc.body(q.RespBody, headerOf(q.RespHeader, "Content-Type")))})
		}
	}
	if runDir == "" {
		return out, fmt.Errorf("format 2 keeps the run's settled state: import from the run's folder, beside its verdict.json")
	}
	b, err := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	if err != nil {
		return out, fmt.Errorf("format 2 keeps the run's settled state, and the run's verdict.json couldn't be read (%v): judge the run (judge -run-dir), then import it", err)
	}
	// The protocol each criteria was judged under, from the rubrics in the run's judgments.json:
	// none found is no protocol, which a test reads as stale.
	protocols := map[string]string{}
	if jb, err := os.ReadFile(filepath.Join(runDir, runfiles.JudgmentsFileName)); err == nil {
		if jf, err := runfiles.ParseJudgments(jb); err == nil {
			for _, e := range jf.Entries {
				if e == nil {
					continue
				}
				first, _, _ := strings.Cut(e.Rubric, "\n")
				if crit, ok := evidenceCriteriaAny(e.Rubric); ok {
					protocols[crit] = first
				}
			}
		}
	}
	var v verdict.Run
	if err := json.Unmarshal(b, &v); err != nil {
		return out, fmt.Errorf("the run's verdict.json: %v", err)
	}
	if v.State == "" {
		return out, fmt.Errorf("the run's verdict.json has no settled state: judge it again with this sax first")
	}
	out.Settled = &importedSettled{State: v.State}
	for _, a := range v.Assertions {
		if a.Reads != "judge_evidence" || a.Judge == nil {
			continue
		}
		j := importedJudged{Criteria: a.Description, Protocol: protocols[a.Description]}
		for _, s := range a.Judge.Samples {
			var cites []string
			for _, c := range s.Evidence {
				if citeShapeRE.MatchString(c) { // an ID, never a quote of the run's text
					cites = append(cites, c)
				}
			}
			j.Samples = append(j.Samples, importedJudgeSample{Pass: s.Pass, Undecided: s.Undecided, Reason: text(s.Reason), Evidence: cites})
		}
		out.Judged = append(out.Judged, j)
	}
	return out, nil
}

// replayParts are a format-2 test record's settled state and recorded judgments.
type replayParts struct {
	format  int
	settled string
	judged  map[string]importedJudged // by criteria
}

// readReplayHeader reads and removes a record file's format-2 parts ("format", "settled",
// "judged"), refusing a format this sax doesn't know and format 2 outside version 2.
func (l *loader) readReplayHeader(n *node) replayParts {
	p := replayParts{format: replayV1}
	if n == nil || n.kind != 'o' {
		return p
	}
	take := func(k string) *node {
		v := n.obj[k]
		if v != nil {
			delete(n.obj, k)
			for i, x := range n.keys {
				if x == k {
					n.keys = append(n.keys[:i:i], n.keys[i+1:]...)
					break
				}
			}
		}
		return v
	}
	if f := take("format"); f != nil {
		v, ok := l.integer(f)
		switch {
		case !ok:
		case v == replayV1:
		case v == replayV2:
			if l.v2(f, "a record file in format 2") {
				p.format = replayV2
			}
		default:
			l.bad(f.path, "format %d isn't a replay format this sax knows (1 or 2): import the run again with this sax", v)
		}
	}
	settled, judged := take("settled"), take("judged")
	if p.format < replayV2 {
		for _, x := range []*node{settled, judged} {
			if x != nil {
				l.bad(x.path, `"settled" and "judged" belong to a record file in format 2`)
			}
		}
		return p
	}
	if settled == nil {
		l.bad(n.path, `a record file in format 2 needs "settled": {"state"}, the state the live run settled`)
	}
	if settled != nil {
		var s importedSettled
		if err := json.Unmarshal(settled.raw(), &s); err != nil || s.State == "" {
			l.bad(settled.path, `settled: want {"state": "pass"}`)
		}
		p.settled = s.State
	}
	if judged != nil {
		var js []importedJudged
		if err := json.Unmarshal(judged.raw(), &js); err != nil {
			l.bad(judged.path, "judged: %v", err)
		}
		p.judged = map[string]importedJudged{}
		for _, j := range js {
			p.judged[j.Criteria] = j
		}
	}
	return p
}

// replayJudge is a test's judge for a format-2 sample's recorded judgments: each call answers
// with the next recorded sample of the criteria the rubric grades, so the engine's own majority
// and citation checks decide as they did live. Criteria not recorded, under another protocol, or
// recorded with another number of samples are stale (stale names it): undecided, and the test
// fails.
func replayJudge(p replayParts, stale *[]string) func(rubric, evidence string) verdict.Sample {
	next := map[string]int{}
	return func(rubric, evidence string) verdict.Sample {
		crit, ok := runfiles.EvidenceCriteria(rubric)
		j, rec := p.judged[crit]
		switch {
		case !ok:
			*stale = append(*stale, "a judged check that isn't criteria: record the run again, or judge it again")
		case !rec:
			*stale = append(*stale, "criteria that weren't judged when the run was recorded: record the run again, or judge it again")
		case j.Protocol != runfiles.EvidenceProtocol:
			*stale = append(*stale, "the evidence judge's protocol changed since "+strconvQuote(crit)+" was recorded: record the run again, or judge it again")
		case len(j.Samples) != sax.EvidenceSamples:
			*stale = append(*stale, fmt.Sprintf("%s was recorded with %d samples, and this sax takes %d: record the run again, or judge it again", strconvQuote(crit), len(j.Samples), sax.EvidenceSamples))
		default:
			s := j.Samples[next[crit]%len(j.Samples)]
			next[crit]++
			return verdict.Sample{Pass: s.Pass, Undecided: s.Undecided, Reason: s.Reason, Evidence: s.Evidence}
		}
		return verdict.Sample{Undecided: true, Reason: "stale"}
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// renamed is a credential's name as the config calls it.
func (sc importScrub) renamed(name string) string {
	if n, ok := sc.rename[name]; ok {
		return n
	}
	return name
}

// citeShapeRE is an evidence pack item's ID.
var citeShapeRE = regexp.MustCompile(`^(?:ex|exa|req|turn|cmd|diff|state):[A-Za-z0-9_./:-]{1,80}$`)

// evidenceCriteriaAny is the criteria of an evidence judge's rubric of any protocol.
func evidenceCriteriaAny(rubric string) (string, bool) {
	first, _, _ := strings.Cut(rubric, "\n")
	if !strings.HasPrefix(first, "sax-evidence-judge/") {
		return "", false
	}
	_, rest, ok := strings.Cut(rubric, runfiles.EvidenceCriteriaOpen)
	i := strings.LastIndex(rest, runfiles.EvidenceCriteriaClose)
	if !ok || i < 0 {
		return "", false
	}
	return rest[:i], true
}

// headerOf is h's first value for name, any case.
func headerOf(h map[string][]string, name string) string {
	for k, vs := range h {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}
