package saxconfig

// Replay format 2: a recorded run imported with everything grading reads of a version-2 case (the
// run's token, the exercise, verify reads, the evidence judge's samples) and the state the live
// run settled. A test of such a sample checks parity: graded offline, it must settle as the live
// run did, and a judged criteria whose text or protocol changed is stale, never passed.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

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
	Isolated float64                  `json:"isolated"`
	Start    float64                  `json:"start"`
	End      float64                  `json:"end"`
	ReadyAt  float64                  `json:"ready_at"`
	Stopping float64                  `json:"stopping"`
	Requests []importedExerciseReq    `json:"requests,omitempty"`
	Answers  []importedExerciseAnswer `json:"answers,omitempty"`
}

type importedExerciseReq struct {
	Phase       string            `json:"phase"`
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Status      int               `json:"status"`
	Body        string            `json:"body,omitempty"`
	Response    string            `json:"response,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	RespHeaders map[string]string `json:"resp_headers,omitempty"`
	BlockedBy   string            `json:"blocked_by,omitempty"`
	Refused     string            `json:"refused,omitempty"`
	Replay      string            `json:"replay,omitempty"`
	Using       []string          `json:"using,omitempty"`
	At          float64           `json:"at"`
}

type importedExerciseAnswer struct {
	ID          string            `json:"id"`
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Status      int               `json:"status"`
	Body        string            `json:"body,omitempty"`
	Response    string            `json:"response,omitempty"`
	RespHeaders map[string]string `json:"resp_headers,omitempty"`
	Error       string            `json:"error,omitempty"`
	At          float64           `json:"at"`
}

type importedVerifyRead struct {
	Phase       string            `json:"phase"`
	At          float64           `json:"at"`
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url"`
	Status      int               `json:"status"`
	Response    string            `json:"response,omitempty"`
	RespHeaders map[string]string `json:"resp_headers,omitempty"`
	BlockedBy   string            `json:"blocked_by,omitempty"`
	Refused     string            `json:"refused,omitempty"`
	TokenURL    bool              `json:"token_url,omitempty"`
}

type importedSettled struct {
	State string `json:"state"`
}

// importedJudged is one judged assertion's recorded samples: criteria's (the evidence judge's,
// bound to the protocol and the pack it read: PackSHA256 is the hash of the pack the sample itself
// makes), or a judged check's by its rubric.
type importedJudged struct {
	Criteria   string                `json:"criteria,omitempty"`
	Rubric     string                `json:"rubric,omitempty"`
	Protocol   string                `json:"protocol,omitempty"`
	PackSHA256 string                `json:"pack_sha256,omitempty"`
	Samples    []importedJudgeSample `json:"samples"`
}

type importedJudgeSample struct {
	Pass      bool     `json:"pass"`
	Undecided bool     `json:"undecided,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Evidence  []string `json:"evidence,omitempty"`
}

// Recorded is how a format-2 sample came to be (spec §8.2): Provenance "reference" for a run of the case's reference
// (experience record), the case and task version it ran, and the sax that recorded it. An import without it is a
// recorded run of any other kind (samples import).
type Recorded struct {
	Provenance  string `json:"provenance"`
	Case        string `json:"case"`
	TaskVersion string `json:"task_version,omitempty"`
	By          string `json:"by,omitempty"`
}

// ProvenanceReference is a sample recorded from the case's reference by experience record.
const ProvenanceReference = "reference"

// importedV2 is what format 2 adds to an import.
type importedV2 struct {
	Format   int                             `json:"format"`
	Recorded *Recorded                       `json:"recorded,omitempty"`
	RunToken string                          `json:"run_token,omitempty"`
	Given    []string                        `json:"given,omitempty"`
	Exercise *importedExercise               `json:"exercise,omitempty"`
	Verify   map[string][]importedVerifyRead `json:"verify,omitempty"`
	Settled  *importedSettled                `json:"settled,omitempty"`
	Judged   []importedJudged                `json:"judged,omitempty"`
}

// citeMap is where the run's requests and commands are in the import (the import drops some), by
// their positions in the run: the evidence judge's req:<i> and cmd:<i> name the run's.
type citeMap struct{ req, cmd map[int]int }

// remap is a cite as the import's pack names its item: req:<i> and cmd:<i> moved to the import's
// positions, other cites as they are; ok false when the import dropped the item it names.
func (m citeMap) remap(cite string) (string, bool) {
	c := strings.TrimSpace(cite)
	open, close := "", ""
	if len(c) >= 2 && c[0] == '[' && c[len(c)-1] == ']' {
		open, close, c = "[", "]", c[1:len(c)-1]
	}
	kind, num, ok := strings.Cut(c, ":")
	at := map[string]map[int]int{"req": m.req, "cmd": m.cmd}[kind]
	i, err := strconv.Atoi(num)
	if !ok || at == nil || err != nil || strconv.Itoa(i) != num {
		return cite, true
	}
	j, kept := at[i]
	if !kept {
		return cite, false
	}
	return open + kind + ":" + strconv.Itoa(j) + close, true
}

// pendingPack is the placeholder of the i-th judged entry's pack hash until ImportRecord binds it.
func pendingPack(i int) string { return "sha256-pending-" + strconv.Itoa(i) }

// maxVerdictFile bounds the run's verdict.json an import reads.
const maxVerdictFile = 16 << 20

// importV2 is format 2's part of r's import: the run's token, the credentials given, the exercise,
// verify reads, and, from the run's verdict.json in runDir, the settled state and the judged
// assertions' samples (criteria's with the protocol they were judged under, and their cites as
// the import's pack names the items). The texts are scrubbed as the rest of the import is (text).
func importV2(r *rec.Record, runDir string, sc importScrub, text func(string) string, cites citeMap) (importedV2, error) {
	out := importedV2{Format: replayV2, RunToken: r.RunToken}
	given := map[string]bool{}
	for _, n := range r.Given {
		given[sc.renamed(n)] = true
	}
	for _, h := range r.Handovers {
		for _, n := range h.Credentials {
			given[sc.renamed(n)] = true
		}
	}
	out.Given = slices.Sorted(maps.Keys(given))
	if e := r.Exercise; e != nil {
		ie := &importedExercise{Ran: e.Ran, Failed: text(e.Failed), Void: text(e.Void), Isolated: e.Isolated.Seconds(), Start: e.Start.Seconds(),
			End: e.End.Seconds(), ReadyAt: e.ReadyAt.Seconds(), Stopping: e.Stopping.Seconds()}
		for _, q := range e.Requests {
			iq := importedExerciseReq{Phase: q.Phase, Method: q.Method, URL: text(sc.url(q.URL)), Status: q.Status, At: q.At.Seconds(),
				Body: text(sc.body(q.Body, headerOf(q.Header, "Content-Type"))), Response: text(sc.body(q.RespBody, headerOf(q.RespHeader, "Content-Type"))),
				RespHeaders: sc.respHeadersOf(q.RespHeader, text), BlockedBy: text(q.Blocked), Refused: text(q.Refused), Replay: q.Replay}
			for _, h := range keptHeaders {
				if v := headerOf(q.Header, h); v != "" {
					if iq.Headers == nil {
						iq.Headers = map[string]string{}
					}
					iq.Headers[h] = text(v)
				}
			}
			for _, u := range q.Using {
				iq.Using = append(iq.Using, sc.renamed(u))
			}
			ie.Requests = append(ie.Requests, iq)
		}
		for _, a := range e.Answers {
			ie.Answers = append(ie.Answers, importedExerciseAnswer{ID: a.ID, Method: a.Method, URL: text(sc.url(a.URL)), Status: a.Status,
				Body: text(sc.body(a.Body, "application/json")), Response: text(sc.body(a.RespBody, headerOf(a.RespHeader, "Content-Type"))),
				RespHeaders: sc.respHeadersOf(a.RespHeader, text), Error: text(a.Error), At: a.At.Seconds()})
		}
		out.Exercise = ie
	}
	for name, qs := range r.Verify {
		if out.Verify == nil {
			out.Verify = map[string][]importedVerifyRead{}
		}
		for _, q := range qs {
			resp := sc.body(q.RespBody, headerOf(q.RespHeader, "Content-Type"))
			if strings.HasPrefix(name, "app_state:") {
				// An app's own file, read by sax: its fields (a "token" among them) are the app's data, kept as read;
				// the run redacted its secrets, and the text scrub drops any still there.
				resp = string(q.RespBody)
			}
			out.Verify[name] = append(out.Verify[name], importedVerifyRead{Phase: q.Phase, At: q.At.Seconds(), Method: q.Method, URL: text(sc.url(q.URL)), Status: q.Status,
				Response: text(resp), RespHeaders: sc.respHeadersOf(q.RespHeader, text),
				BlockedBy: text(q.Blocked), Refused: text(q.Refused), TokenURL: q.TokenURL})
		}
	}
	if runDir == "" {
		return out, fmt.Errorf("format 2 keeps the run's settled state: import from the run's folder, beside its verdict.json")
	}
	b, err := readBounded(filepath.Join(runDir, "verdict.json"), maxVerdictFile)
	if err != nil {
		return out, fmt.Errorf("format 2 keeps the run's settled state, and the run's verdict.json couldn't be read (%v): judge the run (judge -run-dir), then import it", err)
	}
	var v verdict.Run
	if err := json.Unmarshal(b, &v); err != nil {
		return out, fmt.Errorf("the run's verdict.json: %v", err)
	}
	if v.State == "" {
		return out, fmt.Errorf("the run's verdict.json has no settled state: judge it again with this sax first")
	}
	out.Settled = &importedSettled{State: v.State}
	seen := map[string]bool{}
	for _, a := range v.Assertions {
		if !a.Judged() || a.Judge == nil || !a.Applied {
			continue
		}
		evidence := a.Reads == runfiles.ReadsJudgeEvidence
		key := map[bool]string{true: "criteria\x00", false: "rubric\x00"}[evidence] + a.Description
		if seen[key] {
			continue
		}
		seen[key] = true
		j := importedJudged{Rubric: a.Description}
		if evidence {
			// The protocol the live run judged under, from its own verdict (never looked up by
			// criteria in judgments.json, where two judgings may share them); none is stale.
			j = importedJudged{Criteria: a.Description, Protocol: a.Judge.Protocol, PackSHA256: pendingPack(len(out.Judged))}
		} else if strings.HasPrefix(a.Description, "not: ") {
			continue // a Not's samples are its rubric's, which verdict.json doesn't name apart: not replayed
		}
		for _, s := range a.Judge.Samples {
			var ev []string
			for _, c := range s.Evidence {
				// Every cite as recorded (a quote included, scrubbed): a pass live refused for its
				// cites must stay refused.
				m, kept := c, true
				if evidence {
					m, kept = cites.remap(c)
				}
				if !kept && !s.Undecided {
					return out, fmt.Errorf("the evidence judge's sample of %s cites %s, which the import drops (a request or command it doesn't keep): it can't be replayed", strconvQuote(a.Description), strconvQuote(c))
				}
				ev = append(ev, text(m))
			}
			j.Samples = append(j.Samples, importedJudgeSample{Pass: s.Pass, Undecided: s.Undecided, Reason: text(s.Reason), Evidence: ev})
		}
		out.Judged = append(out.Judged, j)
	}
	return out, nil
}

// readBounded reads a regular file of at most max bytes.
func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("larger than %d MiB", max>>20)
	}
	return b, nil
}

// replayParts are a format-2 test record's settled state and recorded judgments.
type replayParts struct {
	format   int
	settled  string
	recorded *Recorded                 // how the sample came to be; nil when it doesn't say
	reqs     []recordedReq             // the file's requests (recordProofParts): for the scope check
	judged   map[string]importedJudged // criteria's, by criteria
	rubrics  map[string]importedJudged // judged checks', by rubric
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
	settled, judged, recorded := take("settled"), take("judged"), take("recorded")
	if p.format < replayV2 {
		for _, x := range []*node{settled, judged, recorded} {
			if x != nil {
				l.bad(x.path, `"settled", "judged" and "recorded" belong to a record file in format 2`)
			}
		}
		return p
	}
	if recorded != nil {
		var r Recorded
		if err := strictJSON(recorded.raw(), &r); err != nil || r.Provenance != ProvenanceReference || r.Case == "" {
			l.bad(recorded.path, `recorded: want {"provenance": "reference", "case", "task_version", "by"}`)
		} else {
			p.recorded = &r
		}
	}
	if settled == nil {
		l.bad(n.path, `a record file in format 2 needs "settled": {"state"}, the state the live run settled`)
	}
	if settled != nil {
		var s importedSettled
		if err := strictJSON(settled.raw(), &s); err != nil || !slices.Contains(settledStates, s.State) {
			l.bad(settled.path, `settled: want {"state": "pass"}, "fail", "not_graded" or "void"`)
		}
		p.settled = s.State
	}
	p.judged, p.rubrics = map[string]importedJudged{}, map[string]importedJudged{}
	if judged != nil {
		var js []importedJudged
		if err := strictJSON(judged.raw(), &js); err != nil {
			l.bad(judged.path, "judged: %v", err)
		}
		for i, j := range js {
			at := fmt.Sprintf("%s/%d", judged.path, i)
			switch {
			case (j.Criteria == "") == (j.Rubric == ""):
				l.bad(at, `a judged entry names its "criteria" or its "rubric", one of them`)
			case j.Criteria != "" && hasKey(p.judged, j.Criteria), j.Rubric != "" && hasKey(p.rubrics, j.Rubric):
				l.bad(at, "judged: %s is recorded twice", strconvQuote(j.Criteria+j.Rubric))
			case j.Criteria != "":
				p.judged[j.Criteria] = j
			default:
				p.rubrics[j.Rubric] = j
			}
		}
	}
	return p
}

func hasKey(m map[string]importedJudged, k string) bool { _, ok := m[k]; return ok }

// settledStates are the states a run settles (verdict.Settle).
var settledStates = []string{verdict.StatePass, verdict.StateFail, verdict.StateNotGraded, verdict.StateVoid}

// strictJSON decodes b into v, refusing fields v doesn't have and anything after it.
func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one value")
	}
	return nil
}

// replayJudge is a test's judge for a format-2 sample's recorded judgments: each call answers
// with the next recorded sample of the criteria or rubric it grades, so the engine's own majority
// and citation checks decide as they did live. Criteria not recorded, under another protocol, over
// another pack than the one recorded (the sample's evidence changed, so its cites may name other
// items), or recorded with another number of samples are stale (stale names each once):
// undecided, and the test fails. A judged check's rubric not recorded (an advising one, or one
// the live run didn't reach) is undecided: parity fails the test if that changes the state. Safe
// for the engine's concurrent calls (stale grows under its lock; the caller reads it once judging
// has returned).
func replayJudge(p replayParts, stale *[]string) func(rubric, evidence string) verdict.Sample {
	var mu sync.Mutex
	next := map[string]int{}
	said := map[string]bool{}
	staleWhy := func(why string) verdict.Sample {
		if !said[why] {
			said[why] = true
			*stale = append(*stale, why)
		}
		return verdict.Sample{Undecided: true, Reason: "stale"}
	}
	answer := func(key string, j importedJudged) verdict.Sample {
		s := j.Samples[next[key]%len(j.Samples)]
		next[key]++
		return verdict.Sample{Pass: s.Pass, Undecided: s.Undecided, Reason: s.Reason, Evidence: s.Evidence}
	}
	return func(rubric, evidence string) verdict.Sample {
		mu.Lock()
		defer mu.Unlock()
		crit, ok := runfiles.EvidenceCriteria(rubric)
		if !ok {
			if j, rec := p.rubrics[rubric]; rec && len(j.Samples) > 0 {
				if next["rubric\x00"+rubric] >= len(j.Samples) {
					return staleWhy(fmt.Sprintf("the judged check %s takes more samples than the %d recorded: record the run again, or judge it again", strconvQuote(rubric), len(j.Samples)))
				}
				return answer("rubric\x00"+rubric, j)
			}
			return verdict.Sample{Undecided: true, Reason: "no recorded answer for this rubric"}
		}
		j, rec := p.judged[crit]
		sum := sha256.Sum256([]byte(evidence))
		switch {
		case !rec:
			return staleWhy("criteria that weren't judged when the run was recorded: record the run again, or judge it again")
		case j.Protocol != runfiles.EvidenceProtocol:
			return staleWhy("the evidence judge's protocol changed since " + strconvQuote(crit) + " was recorded: record the run again, or judge it again")
		case j.PackSHA256 != hex.EncodeToString(sum[:]):
			return staleWhy("the evidence pack " + strconvQuote(crit) + " was judged on isn't the one this sample makes now (its record or this sax's pack changed): import the run again")
		case len(j.Samples) != sax.EvidenceSamples:
			return staleWhy(fmt.Sprintf("%s was recorded with %d samples, and this sax takes %d: record the run again, or judge it again", strconvQuote(crit), len(j.Samples), sax.EvidenceSamples))
		}
		return answer("criteria\x00"+crit, j)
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
var citeShapeRE = regexp.MustCompile(`^(?:exfail|(?:ex|exa|req|turn|cmd|diff|state):[^\s"]{1,200})$`)

// headerOf is h's first value for name, any case.
func headerOf(h map[string][]string, name string) string {
	for k, vs := range h {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0]
		}
	}
	return ""
}

// SampleRecorded reads a record file's provenance and the state its live run settled: ok when it's in format 2 and
// says how it was recorded.
func SampleRecorded(b []byte) (Recorded, string, bool) {
	var h struct {
		Format   int             `json:"format"`
		Recorded *Recorded       `json:"recorded"`
		Settled  importedSettled `json:"settled"`
	}
	if json.Unmarshal(b, &h) != nil || h.Format != replayV2 || h.Recorded == nil || !slices.Contains(settledStates, h.Settled.State) {
		return Recorded{}, "", false
	}
	return *h.Recorded, h.Settled.State, true
}
