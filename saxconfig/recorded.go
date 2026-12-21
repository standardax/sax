package saxconfig

// recorded: tests whose record is a real run's, recorded once (record_file), so a config's checks
// meet the vendor's real response shapes and its credentials' scopes meet the hosts a real run
// used. A test built only from the author's guesses can't catch a guess both the check and the
// test share.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// maxRecordFile caps a recorded run's file: samples are requests and replies, not downloads.
const maxRecordFile = 4 << 20

// recordFile reads a test's record_file: a path relative to vendor.json's folder, inside it.
// Its problems are named by the test's path and the file's own JSON Pointer.
func (l *loader) recordFile(at *node) *node {
	rel, ok := l.str(at)
	if !ok {
		return nil
	}
	if l.dir == "" {
		l.bad(at.path, "record_file needs the config opened from its folder")
		return nil
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if rel == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		l.bad(at.path, "record_file %q: a path inside the config's folder (samples/x.json)", rel)
		return nil
	}
	// Opened through a root at the config's folder: no symlink, at any level, leads out of it.
	// One open, its size from the handle, and a bounded read.
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		l.bad(at.path, "record_file %q: %v", rel, err)
		return nil
	}
	defer root.Close()
	f, err := root.OpenFile(clean, os.O_RDONLY|oNonblock, 0) // a FIFO doesn't block the open
	if err != nil {
		l.bad(at.path, "record_file %q: no such file inside the config's folder", rel)
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		l.bad(at.path, "record_file %q: not a file", rel)
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, maxRecordFile+1))
	if err != nil {
		l.bad(at.path, "record_file %q: %v", rel, err)
		return nil
	}
	if len(b) > maxRecordFile {
		l.bad(at.path, "record_file %q: larger than %d MiB", rel, maxRecordFile>>20)
		return nil
	}
	// Problems inside it name the file and its own JSON Pointer.
	n, err := parseTreeAt(b, rel+"#")
	if err != nil {
		l.bad(at.path, "record_file %q: %v", rel, err)
		return nil
	}
	l.lastRecord = b
	if n.kind == 'o' {
		if _, ok := n.obj["$comment"]; ok {
			delete(n.obj, "$comment")
			n.keys = slices.DeleteFunc(n.keys, func(k string) bool { return k == "$comment" })
		}
	}
	return n
}

// recordProof is a record file's content b as a test of caseID builds it (readTests): its record,
// with what the case's setup computes. An error when it doesn't read.
func (l *loader) recordProof(b []byte, caseID string) (sax.Proof, error) {
	p, _, err := l.recordProofParts(b, caseID)
	return p, err
}

// recordProofParts is recordProof, with the record file's format-2 parts (its settled state, judgments and
// provenance).
func (l *loader) recordProofParts(b []byte, caseID string) (sax.Proof, replayParts, error) {
	n, err := parseTree(b)
	if err != nil {
		return nil, replayParts{}, err
	}
	before, faults, droppedBefore := len(l.problems), l.faulted(), l.dropped
	if n.kind == 'o' {
		delete(n.obj, "$comment")
		n.keys = slices.DeleteFunc(n.keys, func(k string) bool { return k == "$comment" })
	}
	parts := l.readReplayHeader(n)
	parts.reqs = recordedReqs(n)
	// A format-2 file is read as strictly as a test of it is (readTests), so what an import writes
	// is what its test will load.
	l.strictRec = parts.format == replayV2
	build := append(l.computedState(caseID, n), l.testRecord(n)...)
	if cs, ok := l.casesByID[caseID]; ok && l.strictRec {
		l.declaredAnswers(n, cs)
		l.givenOfCase(n, cs)
	}
	l.strictRec = false
	if len(l.problems) > before || l.faulted() > faults {
		ps := append(Problems(nil), l.problems[before:]...)
		if p := l.work.problem; p != nil && len(ps) == 0 {
			ps = Problems{*p} // past the budget: its problem stands for the rest
		}
		if n := l.dropped - droppedBefore; n > 0 {
			ps = append(ps, Problem{Message: itoa(n) + " more problems weren't listed"})
		}
		l.problems, l.dropped = l.problems[:before], droppedBefore
		return nil, replayParts{}, fmt.Errorf("the import doesn't read as a test record: %v", ps)
	}
	return func(f *sax.Fake) {
		for _, x := range build {
			x(f)
		}
	}, parts, nil
}

// recordedReq is a test request that carried credentials, and its response, for the scope check
// and the hints.
type recordedReq struct {
	method, url string
	using       []string
	resp        any               // the parsed JSON response, or nil
	respText    string            // the response as the sample holds it
	respHeaders map[string]string // the sample's resp_headers
}

// recordedReqs reads a test record's requests for the checks below (nothing else reads them):
// the agent's, and the exercised app's (a format-2 sample's "exercise").
func recordedReqs(n *node) []recordedReq {
	if n == nil || n.kind != 'o' {
		return nil
	}
	out := recordedReqList(n.get("requests"))
	if e := n.get("exercise"); e != nil && e.kind == 'o' {
		out = append(out, recordedReqList(e.get("requests"))...)
	}
	return out
}

// recordedReqList reads one list of a test record's requests.
func recordedReqList(reqs *node) []recordedReq {
	var out []recordedReq
	if reqs == nil || reqs.kind != 'a' {
		return nil
	}
	for _, x := range reqs.arr {
		if x.kind != 'o' {
			continue
		}
		r := recordedReq{}
		if v := x.get("method"); v != nil && v.kind == 's' {
			r.method = v.str
		}
		if v := x.get("url"); v != nil && v.kind == 's' {
			r.url = v.str
		}
		if v := x.get("using"); v != nil && v.kind == 'a' {
			for _, c := range v.arr {
				if c.kind == 's' {
					r.using = append(r.using, c.str)
				}
			}
		}
		if v := x.get("resp_headers"); v != nil && v.kind == 'o' {
			r.respHeaders = map[string]string{}
			for k, h := range v.obj {
				if h.kind == 's' {
					r.respHeaders[k] = h.str
				}
			}
		}
		if v := x.get("response"); v != nil && v.kind == 's' {
			r.respText = v.str
			var j any
			if json.Unmarshal([]byte(v.str), &j) == nil {
				r.resp = j
			}
		}
		out = append(out, r)
	}
	return out
}

// scopeFailures are the requests of a test's record that carried a credential (as the proxy
// records it) outside where the config's credential sends it: in a run, the agent's requests there
// would carry no real value.
func (c *Config) scopeFailures(reqs []recordedReq) []string {
	var out []string
	for _, q := range reqs {
		u, err := url.Parse(q.url)
		if err != nil {
			continue
		}
		for _, name := range q.using {
			cr, ok := c.creds[name]
			if !ok {
				out = append(out, fmt.Sprintf("the record's %s %s carried credential %q, which the config doesn't have", q.method, q.url, name))
				continue
			}
			switch f := cr.Flow.(type) {
			case sax.Signing:
				continue // the agent holds the real value; the proxy swaps nothing
			case sax.MCPOAuth:
				// Scoped to its remote MCP server's URL by sax, not by the config.
				if c.mcpHost(name, u.Host) {
					continue
				}
			case sax.ClientCredentials:
				tok := cr
				tok.Scope = []sax.Pattern{f.TokenURL}
				if saxhook.InScope(tok, u) || saxhook.InScope(cr, u) {
					continue
				}
			default:
				if saxhook.InScope(cr, u) {
					continue
				}
			}
			out = append(out, fmt.Sprintf("the recorded run sent credential %q to %s %s%s, outside its scope: in a run the agent's requests there would carry no real value (add the API's hosts to scope)",
				name, q.method, u.Host, u.Path))
		}
	}
	return out
}

// pathRE finds response paths in an assertion's words: "with response items.*.id ..." and "the
// items.*.id in the response to ...".
var pathRE = []*regexp.Regexp{
	regexp.MustCompile(`with response ([A-Za-z_][A-Za-z0-9_.*#-]*)`),
	regexp.MustCompile(`the ([A-Za-z_][A-Za-z0-9_.*#-]*) in the response`),
}

// pathHints say, for the response paths named in failed assertions, where the same last key sits
// in the record's responses: the check's path is a guess the real response doesn't share.
func pathHints(failed []string, reqs []recordedReq) []string {
	where := map[string]map[string]bool{} // key: the paths it's at
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				p := k
				if path != "" {
					p = path + "." + k
				}
				if where[k] == nil {
					where[k] = map[string]bool{}
				}
				where[k][p] = true
				walk(c, p)
			}
		case []any:
			for _, c := range x {
				walk(c, path+".*")
			}
		}
	}
	for _, q := range reqs {
		if q.resp != nil {
			walk(q.resp, "")
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range failed {
		var paths []string
		for _, re := range pathRE {
			for _, m := range re.FindAllStringSubmatch(f, -1) {
				paths = append(paths, strings.TrimSuffix(m[1], "."))
			}
		}
		for _, path := range paths {
			segs := strings.Split(path, ".")
			leaf := segs[len(segs)-1]
			if leaf == "*" || leaf == "#" || seen[path] {
				continue
			}
			if _, err := strconv.Atoi(leaf); err == nil {
				continue
			}
			seen[path] = true
			at := where[leaf]
			if len(at) == 0 || at[strings.TrimPrefix(path, ".")] || at[norm(path)] {
				continue
			}
			var ps []string
			for p := range at {
				ps = append(ps, strings.TrimPrefix(p, "*."))
			}
			sort.Strings(ps)
			if len(ps) > 3 {
				ps = ps[:3]
			}
			out = append(out, fmt.Sprintf("hint: the record's responses have no %s; they have %s at %s", path, leaf, strings.Join(ps, ", ")))
		}
	}
	return out
}

// norm writes numeric path segments as * (items.0.id as items.*.id), as pathHints records them.
func norm(p string) string {
	segs := strings.Split(p, ".")
	for i, s := range segs {
		if _, err := strconv.Atoi(s); err == nil || s == "#" {
			segs[i] = "*"
		}
	}
	return strings.Join(segs, ".")
}

var stateTmplRE2 = regexp.MustCompile(`\{\{\s*state\s+"([^"]+)"\s*\}\}`)

// computedState is what a case's setup steps that make no request save ("name the run's user":
// {"state": "user", "value": "test-{{runid}}"}), from a recorded run's ID and date: so a recorded
// run can be judged by a config whose checks read that state.
func (l *loader) computedState(caseID string, rec *node) []func(f *sax.Fake) {
	runID, runDate := "ax-fake-run", sax.FakeRunDate
	if rec != nil && rec.kind == 'o' {
		if v := rec.get("run_id"); v != nil && v.kind == 's' && v.str != "" {
			runID = v.str
		}
		if v := rec.get("run_date"); v != nil && v.kind == 's' && v.str != "" {
			runDate = v.str
		}
	}
	state := map[string]string{}
	var order []string
	for _, st := range l.compiled[caseID][0] {
		if st.method != "" || st.hook != nil || len(st.forEach) > 0 {
			continue
		}
		for _, sv := range st.saves {
			if sv.into != "state" || sv.value == "" {
				continue
			}
			v := runIDTmplRE.ReplaceAllLiteralString(sv.value, runID)
			v = runDateTmplRE.ReplaceAllLiteralString(v, runDate)
			v = stateTmplRE2.ReplaceAllStringFunc(v, func(m string) string { return state[stateTmplRE2.FindStringSubmatch(m)[1]] })
			if _, ok := state[sv.key]; !ok {
				order = append(order, sv.key)
			}
			state[sv.key] = v
		}
	}
	vars := l.driveVars[caseID]
	if len(state) == 0 && len(vars) == 0 {
		return nil
	}
	return []func(f *sax.Fake){func(f *sax.Fake) {
		for _, k := range order {
			f.State(k, state[k])
		}
		for k, v := range vars {
			if v.runID {
				f.Var(k, runID)
			} else if v.runDate != nil {
				f.Var(k, shiftDate(runDate, *v.runDate))
			} else if v.state != "" {
				f.Var(k, state[v.state])
			} else {
				f.Var(k, v.text)
			}
		}
	}}
}

// driveVar is a drive's start var as a recorded run's test fills it.
type driveVar struct {
	text, state string
	runID       bool
	runDate     *int // the run's date moved by this many days
}

// noteDriveVars keeps a case's drive start vars, for a recorded run's test: text, a state, or the
// run's ID.
func (l *loader) noteDriveVars(caseID string, d *node) {
	if d == nil || d.kind != 'o' {
		return
	}
	st := d.get("start")
	if st == nil || st.kind != 'o' {
		return
	}
	vs := st.get("vars")
	if vs == nil || vs.kind != 'o' {
		return
	}
	out := map[string]driveVar{}
	for _, k := range vs.keys {
		v := vs.obj[k]
		switch {
		case v.kind == 's':
			out[k] = driveVar{text: v.str}
		case v.kind == 'o' && v.get("run_id") != nil:
			out[k] = driveVar{runID: true}
		case v.kind == 'o' && v.get("run_date") != nil:
			days := 0
			if d := v.get("days"); d != nil && d.kind == 'n' {
				if x, err := d.num.Int64(); err == nil {
					days = int(x)
				}
			}
			out[k] = driveVar{runDate: &days}
		case v.kind == 'o' && v.get("state") != nil && v.get("state").kind == 's':
			out[k] = driveVar{state: v.get("state").str}
		}
	}
	if l.driveVars == nil {
		l.driveVars = map[string]map[string]driveVar{}
	}
	l.driveVars[caseID] = out
}

// mcpHost is whether a remote MCP server of some case takes credential name and is on host: an
// MCP OAuth credential's scope is its server's.
func (c *Config) mcpHost(name, host string) bool {
	for _, cs := range c.cases {
		for _, m := range cs.World.MCP {
			if m.Credential == nil || m.Credential.Name != name || m.URL == "" {
				continue
			}
			if u, err := url.Parse(m.URL); err == nil && strings.EqualFold(u.Host, host) {
				return true
			}
		}
	}
	return false
}
