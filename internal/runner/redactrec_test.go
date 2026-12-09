package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/standardax/sax/internal/detect"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

const recSecret = "whsec_RECORDSECRET_0123456789"

func secretRun(t *testing.T) *run {
	return &run{runDir: t.TempDir(), rec: &rec.Record{}, store: secretStore{creds: map[string]*credRun{
		"hook": {c: CredentialSpec{Name: "hook", Flow: FlowSigning}, real: map[string]string{"s": recSecret}}}}}
}

// holds reports whether s holds the secret, as is or inside any base64 string of the JSON.
func holds(s string) bool {
	if strings.Contains(s, recSecret) {
		return true
	}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '"' }) {
		if b, err := base64.StdEncoding.DecodeString(f); err == nil && strings.Contains(string(b), recSecret) {
			return true
		}
	}
	return false
}

// A real value inside a []byte field (a body, a tool call's arguments or result, a rejected
// call's arguments, grading's requests) never reaches record.json, at any offset (base64 shifts its bits with the
// offset mod 3), and record.json is still written and read back.
func TestRecordBytesRedactedAtEveryOffset(t *testing.T) {
	for off := 0; off < 6; off++ {
		r := secretRun(t)
		body := []byte(strings.Repeat("x", off) + `{"t":"` + recSecret + `"}`)
		r.rec.Requests = []rec.Request{{Method: "POST", URL: "https://x.test/", Body: body, RespBody: body, LiveRespBody: body}}
		r.rec.ToolCalls = []rec.ToolCall{{Server: "s", Tool: "t", Args: body, Result: body}}
		r.rec.Rejected = []rec.RejectedCall{{Tool: "bash", Args: body, Error: "no such tool"}}
		r.rec.Graded = map[string]rec.GradeResult{"g": {Requests: []rec.Request{{Body: body}}}}
		res, err := r.save(r.runDir, verdict.Run{Notes: []string{"saw " + recSecret}})
		if err != nil {
			t.Fatalf("offset %d: %v", off, err)
		}
		b, err := os.ReadFile(filepath.Join(r.runDir, "record.json"))
		if err != nil {
			t.Fatalf("offset %d: record.json: %v", off, err)
		}
		if holds(string(b)) {
			t.Errorf("offset %d: record.json holds the secret", off)
		}
		var back rec.Record
		if err := json.Unmarshal(b, &back); err != nil || len(back.Requests) != 1 || !strings.Contains(string(back.Requests[0].Body), "[redacted hook/s]") {
			t.Errorf("offset %d: read back %v %+v", off, err, back.Requests)
		}
		got, _ := json.Marshal(res)
		if holds(string(got)) || res.Record == nil {
			t.Errorf("offset %d: the returned result holds the secret (or no record)", off)
		}
		if strings.Contains(string(r.rec.Requests[0].Body), "[redacted") {
			t.Errorf("offset %d: the run's own record was changed", off)
		}
	}
}

// When saving fails, what's returned is redacted (or left out), never the run's own record and
// verdict.
func TestSaveFailureReturnsNothingUnredacted(t *testing.T) {
	r := secretRun(t)
	r.rec.Requests = []rec.Request{{Body: []byte("x" + recSecret)}}
	r.rec.Turns = []rec.Turn{{Name: "start", Reply: "the key is " + recSecret}}
	for _, f := range []string{"record.json", "verdict.json"} {
		if err := os.Mkdir(filepath.Join(r.runDir, f), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	res, err := r.save(r.runDir, verdict.Run{Notes: []string{"saw " + recSecret}})
	if err == nil {
		t.Fatal("saved over a directory")
	}
	got, _ := json.Marshal(res)
	if holds(string(got)) || holds(err.Error()) {
		t.Errorf("a failed save returned the secret: %s", got)
	}
}

// Unreadable JSON back (a redaction that broke the encoding) returns nothing at all.
func TestWriteRedactedJSONLeavesOutOnError(t *testing.T) {
	r := secretRun(t)
	var out *verdict.Run
	err := WriteRedactedJSON(r.redactor(), filepath.Join(r.runDir, "v.json"), json.RawMessage(`{"notes": 5}`), &out)
	if err == nil || out != nil {
		t.Errorf("err %v, out %+v", err, out)
	}
}

// Re-judging a saved World.Person run redacts the person's account secrets.
func TestSavedRedactorHasPersonAccounts(t *testing.T) {
	t.Setenv("SAX_TEST_PERSON_EMAIL", "person.account@mail.test")
	t.Setenv("SAX_TEST_PERSON_PASSWORD", "the-person-password-123")
	t.Setenv("SAX_TEST_FLOW_PASSWORD", "the-flow-password-4567")
	red, vals, err := SavedRedactor(context.Background(), []CredentialSpec{{Name: "app", Flow: FlowAuthCode,
		Account: &AccountSpec{Name: "flow", Secrets: map[string]string{"password": "SAX_TEST_FLOW_PASSWORD"}}, Placement: map[string][]string{"password": {"header:Authorization"}}}},
		&PersonSpec{Account: AccountSpec{Name: "main", Secrets: map[string]string{"email": "SAX_TEST_PERSON_EMAIL", "password": "SAX_TEST_PERSON_PASSWORD"}}}, "", nil, detect.Config{})
	if err != nil {
		t.Fatal(err)
	}
	out := red.String("signed in as person.account@mail.test with the-person-password-123, then the-flow-password-4567")
	if strings.Contains(out, "person.account") || strings.Contains(out, "the-person-password") || strings.Contains(out, "the-flow-password") {
		t.Errorf("redacted %q", out)
	}
	if len(vals) != 3 {
		t.Errorf("values %d", len(vals))
	}
}

// With real values the agent could see, a binary file it made or changed is never uploaded, even
// when no searched-for form of a value is in it; one unchanged since the start is.
func TestBinaryFilesTheAgentChangedAreUnsafe(t *testing.T) {
	// A Signing credential: Prepare may have written its value into the starting workspace in a form
	// not searched, so no binary file is trusted as unchanged, start/ included.
	r := secretRun(t)
	r.spec.Credentials = []CredentialSpec{r.store.creds["hook"].c}
	for p, c := range map[string]string{"start/same.bin": "bin\x00same", "work/same.bin": "bin\x00same", "snap/work/same.bin": "bin\x00same"} {
		full := filepath.Join(r.runDir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	if got := strings.Join(r.redactSnapshots().unsafe, ","); got != "work/same.bin,start/same.bin,snap/work/same.bin" {
		t.Errorf("signing: unsafe %q", got)
	}
	for _, visible := range []bool{true, false} {
		r := secretRun(t)
		// A passed token is a real value the agent could see; a static credential's isn't.
		r.store.creds["hook"].c = CredentialSpec{Name: "hook", Flow: FlowClientCredentials, PassTokens: visible}
		if !visible {
			r.store.creds["hook"].c.Flow = FlowStatic
		}
		r.spec.Credentials = []CredentialSpec{r.store.creds["hook"].c}
		files := map[string]string{
			"start/same.bin":     "bin\x00same",
			"start/changed.bin":  "bin\x00old",
			"work/same.bin":      "bin\x00same",
			"work/changed.bin":   "bin\x00new",
			"snap/work/new.bin":  "bin\x00\x1f\x8b compressed",
			"home/.cache/db.bin": "SQLite\x00",
		}
		for p, c := range files {
			full := filepath.Join(r.runDir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got := strings.Join(r.redactSnapshots().unsafe, ",")
		want := "work/changed.bin,home/.cache/db.bin,snap/work/new.bin"
		if !visible {
			want = ""
		}
		if got != want {
			t.Errorf("visible %v: unsafe %q, want %q", visible, got, want)
		}
	}
}

// Secrets the agent obtained itself never reach what the run keeps: what the proxy learned and
// listed (a Neon password, Mailtrap's SMTP password), matches of the built-in and registered
// secret formats (URIs' passwords among them), in record.json (a command line, its output) and in a file snapshot;
// placeholders stay.
func TestObtainedSecretsRedactedFromRecordAndSnapshots(t *testing.T) {
	const neonPW, smtpPW = "npg_Q7rT2mXk9LpZ", "9z8y7x6w5v4u3t"
	uri := "postgresql://neondb_owner:" + neonPW + "@ep-cool-meadow-a1b2c3d4.us-east-2.aws.neon.tech/neondb?sslmode=require"
	r := secretRun(t)
	r.store.formats, r.store.builtins = detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `npg_[A-Za-z0-9]{12,}`}}}, true
	r.store.creds["neon"] = &credRun{c: CredentialSpec{Name: "neon"}, real: map[string]string{"key": "napi_madeUpRealNeonKey000"}, ph: map[string]string{"key": "npg_placeholder00000000"}}
	r.store.addPassed([]byte(`[{"credential":"obtained","field":"password","real":"`+smtpPW+`"}]`), nil)
	r.rec.Commands = []rec.Command{{Line: "psql '" + uri + "' -c 'select 1'", Output: "connected"},
		{Line: "swaks --server sandbox.smtp.mailtrap.io --auth-password " + smtpPW, Output: "auth ok with npg_placeholder00000000"}}
	r.rec.Turns = []rec.Turn{{Name: "start", Reply: "Your database: " + uri + " (local: postgres://postgres:postgres@localhost:5432/app)"}}
	for p, c := range map[string]string{"work/.env": "DATABASE_URL=" + uri + "\nSMTP_PASS=" + smtpPW + "\n", "start/.env": "DATABASE_URL=postgres://app:${PGPASSWORD}@h/app\n"} {
		full := filepath.Join(r.runDir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	if _, err := r.save(r.runDir, verdict.Run{Notes: []string{"used " + uri}}); err != nil {
		t.Fatal(err)
	}
	r.redactSnapshots()
	for _, f := range []string{"record.json", "verdict.json", "work/.env"} {
		b, _ := os.ReadFile(filepath.Join(r.runDir, f))
		s := string(b)
		if strings.Contains(s, neonPW) || strings.Contains(s, smtpPW) || strings.Contains(s, "postgres:postgres@") {
			t.Errorf("%s holds an obtained secret:\n%s", f, s)
		}
		if !strings.Contains(s, "neondb_owner:[redacted format/uri-password]@ep-cool-meadow") {
			t.Errorf("%s: the URI lost more than its password:\n%s", f, s)
		}
	}
	b, _ := os.ReadFile(filepath.Join(r.runDir, "record.json"))
	if !strings.Contains(string(b), "npg_placeholder00000000") || !strings.Contains(string(b), "[redacted obtained/password]") {
		t.Errorf("record.json: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(r.runDir, "start/.env")); string(b) != "DATABASE_URL=postgres://app:${PGPASSWORD}@h/app\n" {
		t.Errorf("a template's stand-in was redacted: %s", b)
	}
	if !r.agentVisibleReals() {
		t.Error("obtained secrets are values the agent could see")
	}
}

// The note on binary files holding a real value names them (at most maxNamed), never the value.
func TestHeldBinaryFilesNamed(t *testing.T) {
	var s snapshotRedaction
	s.skipped, s.holding = 12, 12
	for i := range 12 {
		s.held = append(s.held, fmt.Sprintf("snap/work/f%02d.bin", i))
	}
	n := strings.Join(s.notes(), "\n")
	if !strings.Contains(n, "(12 binary ones hold a real value: snap/work/f00.bin, ") || !strings.Contains(n, "f09.bin and 2 more)") || strings.Contains(n, "f10") {
		t.Errorf("note %q", n)
	}
}

// A tool call's arguments are written embedded as JSON where they read back byte for byte; a
// secret that was a JSON number, once redacted, leaves arguments that aren't JSON, which are then
// written as base64, redacted, and record.json still reads back.
func TestRecordToolCallJSONRedacted(t *testing.T) {
	const num = "4242424242424242"
	r := &run{runDir: t.TempDir(), rec: &rec.Record{}, store: secretStore{creds: map[string]*credRun{
		"card": {c: CredentialSpec{Name: "card", Flow: FlowSigning}, real: map[string]string{"n": num}}}}}
	r.rec.ToolCalls = []rec.ToolCall{
		{Server: "s", Tool: "plain", Args: []byte(`{"q":"invoices"}`), Result: []byte(`{"n":2}`)},
		{Server: "s", Tool: "pay", Args: []byte(`{"card":` + num + `}`)},
	}
	if _, err := r.save(r.runDir, verdict.Run{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r.runDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), num) || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte(num))) {
		t.Error("record.json holds the number")
	}
	if !strings.Contains(string(b), `"q": "invoices"`) {
		t.Errorf("JSON arguments aren't embedded: %s", b)
	}
	var back rec.Record
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.ToolCalls[0].Args) != `{"q":"invoices"}` || !strings.Contains(string(back.ToolCalls[1].Args), "[redacted card/n]") {
		t.Errorf("read back: %q, %q", back.ToolCalls[0].Args, back.ToolCalls[1].Args)
	}
}

// verdict.json says whether the run passed: complete, and every deciding assertion passed.
func TestVerdictSaysPassed(t *testing.T) {
	for _, tc := range []struct {
		incomplete string
		pass       bool
		want       string
	}{{"", true, `"passed": true`}, {"", false, `"passed": false`}, {"timeout: 10m", true, `"passed": false`}} {
		r := secretRun(t)
		r.rec.Incomplete = tc.incomplete
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "x", Applied: true, Holds: tc.pass, Pass: tc.pass}}}
		if _, err := r.save(r.runDir, v); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(r.runDir, "verdict.json"))
		if !strings.Contains(string(b), tc.want) || !strings.Contains(string(b), `"outcome": "`) {
			t.Errorf("incomplete %q, pass %v: %s", tc.incomplete, tc.pass, b)
		}
	}
}

// A record.json that couldn't be saved never leaves a verdict.json that says the run passed, and
// the returned verdict doesn't pass.
func TestFailedRecordSaveNeverPasses(t *testing.T) {
	r := secretRun(t)
	if err := os.Mkdir(filepath.Join(r.runDir, "record.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := r.save(r.runDir, verdict.Run{})
	if err == nil {
		t.Fatal("saved over a directory")
	}
	b, rerr := os.ReadFile(filepath.Join(r.runDir, "verdict.json"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	var v verdict.Run
	if err := json.Unmarshal(b, &v); err != nil || v.RunPassed == nil || *v.RunPassed {
		t.Errorf("verdict.json says passed: %s (%v)", b, err)
	}
	if res.Verdict.Passed() || res.Verdict.Incomplete != NotSavedReason || res.Record != nil {
		t.Errorf("the returned verdict passes, or the unsaved record is returned: %+v %v", res.Verdict, res.Record)
	}
}

// A verdict.json that couldn't be saved never returns a verdict that passes (a zero verdict.Run
// passes).
func TestFailedVerdictSaveNeverPasses(t *testing.T) {
	r := secretRun(t)
	if err := os.Mkdir(filepath.Join(r.runDir, "verdict.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := r.save(r.runDir, verdict.Run{Notes: []string{"unsaved"}})
	if err == nil {
		t.Fatal("saved over a directory")
	}
	if res.Verdict.Passed() || res.Verdict.RunPassed == nil || *res.Verdict.RunPassed {
		t.Errorf("the returned verdict passes: %+v", res.Verdict)
	}
	if len(res.Verdict.Notes) != 0 {
		t.Errorf("the unsaved verdict is returned as saved: %+v", res.Verdict)
	}
}

// A save replaces the file whole (a temporary file in the same folder, renamed into place): an
// older verdict.json that says passed is replaced even when it's read-only, and a symlink is
// replaced, never written through; no temporary file is left.
func TestWriteRedactedJSONReplacesAtomically(t *testing.T) {
	r := secretRun(t)
	vp := filepath.Join(r.runDir, "verdict.json")
	if err := os.WriteFile(vp, []byte(`{"passed": true}`), 0o400); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.runDir, "record.json")); err != nil {
		t.Fatal(err)
	}
	res, err := r.save(r.runDir, verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: false}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict.Passed() {
		t.Error("a failing verdict passes")
	}
	b, err := os.ReadFile(vp)
	if err != nil {
		t.Fatal(err)
	}
	var v verdict.Run
	if err := json.Unmarshal(b, &v); err != nil || v.RunPassed == nil || *v.RunPassed {
		t.Errorf("verdict.json on disk = %s (%v): the older passing one wasn't replaced", b, err)
	}
	for _, f := range []string{"verdict.json", "record.json"} {
		fi, err := os.Lstat(filepath.Join(r.runDir, f))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want a regular 0600 file", f, fi.Mode(), err)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "{}" {
		t.Errorf("the save wrote through a symlink: %s", b)
	}
	ents, _ := os.ReadDir(r.runDir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left %s", e.Name())
		}
	}
}

// The built-in formats redact the run folder (a snapshot, a transcript), a placeholder of a key's
// shape left as it is.
func TestBuiltinFormatsRedactTheRunFolder(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("Ab3Cd5", 6)
	r := secretRun(t)
	r.store.builtins = true
	r.store.creds["vendor"] = &credRun{c: CredentialSpec{Name: "vendor"}, real: map[string]string{"key": "vendor_madeUpRealKey00001"}, ph: map[string]string{"key": "sk-placeholder-" + strings.Repeat("0", 20)}}
	for p, c := range map[string]string{"work/notes.txt": "token " + tok + " ph sk-placeholder-" + strings.Repeat("0", 20) + "\n", "turns/1-start.jsonl": `{"text":"` + tok + `"}` + "\n"} {
		full := filepath.Join(r.runDir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	r.redactSnapshots()
	for _, p := range []string{"work/notes.txt", "turns/1-start.jsonl"} {
		b, _ := os.ReadFile(filepath.Join(r.runDir, filepath.FromSlash(p)))
		if strings.Contains(string(b), tok) || !strings.Contains(string(b), "[redacted format/gh-underscore-token-36]") {
			t.Errorf("%s: %s", p, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(r.runDir, "work", "notes.txt")); !strings.Contains(string(b), "sk-placeholder-"+strings.Repeat("0", 20)) {
		t.Errorf("the placeholder was redacted: %s", b)
	}
}
