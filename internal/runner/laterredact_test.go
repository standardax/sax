package runner

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/standardax/sax/internal/detect"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// A KeyPattern with no prefix (a vendor's bare alphanumeric keys) matches inside the base64 the
// JSON writes a body as, in a field's name and in a time: record.json is still saved, its bodies
// read back unchanged, and a key in a string field, a body or a map's key is still redacted.
func TestKeyPatternNeverCorruptsRecordBodies(t *testing.T) {
	const key = "AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	red := redact.New(nil, redact.Options{Patterns: []*regexp.Regexp{
		regexp.MustCompile(`[A-Za-z0-9]{32}`), regexp.MustCompile(`[a-z_]{16}`), regexp.MustCompile(`[0-9T:-]{19}`)},
		PatternTo: redact.Marker("obtained", "key")})
	body := []byte(strings.Repeat(`{"name":"widget","description":"an ordinary product body"}`, 4))
	r := &rec.Record{Requests: []rec.Request{{Method: "POST", URL: "https://x.test/?k=" + key, Body: body,
		RespBody: []byte(`{"key":"` + key + `"}`), LiveRespHeader: map[string][]string{"X": {"y"}}}},
		ToolCalls: []rec.ToolCall{{Server: "s", Tool: "t", Args: []byte(`{"q":"` + key + `"}`), Result: []byte("not json " + key)}},
		Graded:    map[string]rec.GradeResult{"g": {Requests: []rec.Request{{Body: body}}}},
		State:     map[string]string{"k": key}}
	var out *rec.Record
	path := filepath.Join(t.TempDir(), "record.json")
	if err := WriteRedactedJSON(red, path, r, &out); err != nil {
		t.Fatal(err)
	}
	if string(out.Requests[0].Body) != string(body) || string(out.Graded["g"].Requests[0].Body) != string(body) {
		t.Errorf("a body changed: %q", out.Requests[0].Body)
	}
	if out.Requests[0].LiveRespHeader == nil {
		t.Error("a field whose name a pattern matches was lost")
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), key) || strings.Contains(string(out.Requests[0].RespBody), key) || strings.Contains(string(out.ToolCalls[0].Args), key) ||
		strings.Contains(string(out.ToolCalls[0].Result), key) {
		t.Errorf("the key survived:\n%s", b)
	}
	if !strings.Contains(out.Requests[0].URL, "[redacted obtained/key]") || out.State["k"] != "[redacted obtained/key]" {
		t.Errorf("string fields: %q %v", out.Requests[0].URL, out.State)
	}
}

// A secret the run learned after a turn's transcript, a line of the proxy's record (or a copy
// cut short) and the judge's cache were written is redacted from them at the end; the record's
// lines still read, their bodies decode, and a line holding nothing stays byte for byte.
func TestLateSecretsRedactedFromTurnsAndProxyRecord(t *testing.T) {
	const late = "late_obtained_SECRET_0123456789"
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `late_[A-Za-z0-9_]{20,}`}}}
	plain := `{"t":"2026-12-06T00:00:00Z","request":{"method":"GET","url":"https://x.test/plain","status":200}}`
	bodyLine, _ := json.Marshal(proxy.Line{Request: rec.Request{Method: "POST", URL: "https://x.test/?t=" + late,
		Body: []byte(strings.Repeat("an ordinary body without secrets ", 4) + late)}})
	files := map[string]string{
		"turns/1-start.jsonl":                   `{"type":"tool_result","content":"token: ` + late + `"}` + "\n",
		"proxy/out/requests.jsonl":              plain + "\n" + string(bodyLine) + "\n" + `{"t":"cut short ` + late,
		"proxy/out/requests.jsonl.incomplete":   string(bodyLine) + "\n",
		"proxy/out/tool-calls.jsonl":            `{"t":"2026-12-06T00:00:00Z","call":{"server":"s","tool":"t","result":{"text":"` + late + `"}}}` + "\n",
		"proxy/out/tool-calls.jsonl.incomplete": `{"t":"2026-12-06T00:00:00Z","call":{"server":"s","tool":"t","result":"` + base64.StdEncoding.EncodeToString([]byte("x\x00"+late)) + `"}}` + "\n",
		"judgments.json":                        `{"version":1,"entries":{"0123456789abcdef0123456789abcdef":{"reason":"saw ` + late + `","n":0.25}}}`,
	}
	for p, c := range files {
		full := filepath.Join(r.runDir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte(c), 0o600)
	}
	r.store.addPassed([]byte(`[{"credential":"obtained","field":"bearer","real":"`+late+`"}]`), nil)
	if n := r.redactSnapshots().notes(); len(n) > 0 {
		t.Errorf("notes %q", n)
	}
	for p := range files {
		b, _ := os.ReadFile(filepath.Join(r.runDir, filepath.FromSlash(p)))
		if strings.Contains(string(b), late) || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte(late))[4:20]) {
			t.Errorf("%s keeps a value learned after it was written:\n%s", p, b)
		}
	}
	b, _ := os.ReadFile(filepath.Join(r.runDir, "proxy", "out", "requests.jsonl"))
	lines := strings.Split(string(b), "\n")
	if lines[0] != plain {
		t.Errorf("a line holding nothing changed: %s", lines[0])
	}
	var l proxy.Line
	if err := json.Unmarshal([]byte(lines[1]), &l); err != nil || !strings.HasPrefix(string(l.Request.Body), "an ordinary body without secrets") ||
		!strings.HasSuffix(string(l.Request.Body), "[redacted obtained/bearer]") {
		t.Errorf("line %q: %v %q", lines[1], err, l.Request.Body)
	}
	b, _ = os.ReadFile(filepath.Join(r.runDir, "judgments.json"))
	if !strings.Contains(string(b), "0123456789abcdef0123456789abcdef") || !strings.Contains(string(b), "0.25") {
		t.Errorf("judgments.json lost its key or a number: %s", b)
	}
}

// An interrupted run never read its record, so its issued substitutes weren't known: they're read
// from proxy/out/issued.json, and a registered format doesn't clobber them in a transcript.
func TestIssuedSubstitutesKeptAfterAnInterrupt(t *testing.T) {
	const sub = "AbCdEfGhIjKlMnOpQrStUvWxYz012345"
	r := secretRun(t)
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `AbCd[A-Za-z0-9]{28}`}}}
	os.MkdirAll(filepath.Join(r.runDir, "proxy", "out"), 0o700)
	os.MkdirAll(filepath.Join(r.runDir, "turns"), 0o700)
	is, _ := json.Marshal([]proxy.Issued{{Credential: "c", Field: "access_token", Substitute: sub}})
	os.WriteFile(filepath.Join(r.runDir, "proxy", "out", "issued.json"), is, 0o600)
	os.WriteFile(filepath.Join(r.runDir, "turns", "1-a.jsonl"), []byte(`{"token":"`+sub+`"}`+"\n"), 0o600)
	r.redactSnapshots()
	if b, _ := os.ReadFile(filepath.Join(r.runDir, "turns", "1-a.jsonl")); !strings.Contains(string(b), sub) {
		t.Errorf("the substitute was redacted: %s", b)
	}
}

// A binary file holding a match of a registered format (a key the agent obtained that the proxy never
// learned) is held and never uploaded, though the agent was handed no real value.
func TestBinaryFileWithAKeyPatternIsUnsafe(t *testing.T) {
	r := secretRun(t)
	r.store.creds["hook"].c.Flow = FlowStatic
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `vk_[a-z0-9]{12}`}}}
	full := filepath.Join(r.runDir, "snap", "work", "keys.db")
	os.MkdirAll(filepath.Dir(full), 0o755)
	os.WriteFile(full, []byte("SQLite\x00vk_abcdef123456\x00"), 0o644)
	res := r.redactSnapshots()
	if len(res.unsafe) != 1 || res.unsafe[0] != "snap/work/keys.db" || res.holding != 1 {
		t.Errorf("unsafe %q, holding %d", res.unsafe, res.holding)
	}
}

// A page skill installed before the run's values were loaded is read again once they are: a page
// echoing one refuses the run, naming the skill, never the value; the candidate's page skills too.
func TestPageSkillsRescannedWithTheRunsValues(t *testing.T) {
	for _, replay := range []bool{false, true} {
		r := secretRun(t)
		sk := []Skill{{Name: "docs", Page: "https://docs.vendor.test/quickstart"}}
		if replay {
			r.spec.Replay = &Replay{Skills: sk}
		} else {
			r.spec.Skills = sk
		}
		p := filepath.Join(r.runDir, "home", ".claude", "skills", "docs", "SKILL.md")
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("# Quickstart\n\nYour key: "+recSecret+"\n"), 0o600)
		err := r.rescanPageSkills()
		if err == nil || !strings.Contains(err.Error(), `skill "docs"`) || strings.Contains(err.Error(), recSecret) {
			t.Errorf("replay %v: %v", replay, err)
		}
		os.WriteFile(p, []byte("# Quickstart\n\nNo key here.\n"), 0o600)
		if err := r.rescanPageSkills(); err != nil {
			t.Errorf("replay %v: a clean page: %v", replay, err)
		}
	}
}

// Every password the run mints for the proxy (a local MCP server's, the browser's, the person's)
// is redacted from what the run keeps.
func TestProxyPasswordsRedacted(t *testing.T) {
	r := secretRun(t)
	r.store.addProxySecret("browser", "0123456789abcdef0123456789abcdef")
	if got := r.redactor().String("proxy auth 0123456789abcdef0123456789abcdef failed"); got != "proxy auth [redacted proxy/browser] failed" {
		t.Errorf("%q", got)
	}
}

// The walk keeps a map's declared key and value types: interface keys and values included.
func TestRedactValueInterfaceMaps(t *testing.T) {
	red := redact.New([]redact.Set{{{Value: recSecret, To: "[x]"}}}, redact.Options{})
	in := map[any]any{recSecret: []any{recSecret, 1.5}, 2: map[string]any{"k": recSecret}}
	out := redactValue(red, in)
	b := fmt.Sprint(out)
	if strings.Contains(b, recSecret) || !strings.Contains(b, "[x]") || !strings.Contains(b, "1.5") {
		t.Errorf("%s", b)
	}
}
