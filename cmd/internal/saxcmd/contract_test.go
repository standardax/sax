package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/refusal"
)

func noEnv(string) string { return "" }

// contractRun is a minimal new form's result: one use case that passed.
func contractRun() clicontract.Output {
	return clicontract.Output{Schema: clicontract.SchemaTest, Command: "sax test use", Version: "0.3.0",
		Data: &clicontract.Data{Header: clicontract.Header{Subject: "sax.yaml", Stages: []string{"use"}, Harnesses: []string{"claude-code"},
			Est: clicontract.Est(0.18), CapUSD: clicontract.USD(5), ElapsedS: 61},
			Stages: []clicontract.StageRow{{Stage: "use", Tested: "1 attempt, 1 case", Counts: clicontract.Counts{Pass: clicontract.N(1), Fail: clicontract.N(0)}}},
			Cases: []clicontract.CaseRow{{Case: "use/who-signed", Stage: "use", Counts: clicontract.Counts{Pass: clicontract.N(1), Fail: clicontract.N(0)},
				Facts: []clicontract.Fact{{ID: "reply", Text: "the reply names Bo Chen"}}}}},
		Next: []clicontract.Next{{Command: "sax test use --full --harness claude-code,codex --max-usd <cap>", What: "every use case", Cost: clicontract.Est(1)}}}
}

// oneObject decodes s as exactly one JSON envelope.
func oneObject(t *testing.T, s string) clicontract.Envelope {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	var e clicontract.Envelope
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("not an envelope: %v\n%s", err, s)
	}
	if dec.More() {
		t.Fatalf("more than one JSON value:\n%s", s)
	}
	return e
}

// Under --format json a new form prints one envelope on stdout and nothing on stderr, its error
// on that envelope when it has data (a --fail-on threshold's).
func TestEmitContractJSONOneObject(t *testing.T) {
	var out, errw bytes.Buffer
	if code := emitContract(contractRun(), "json", false, contractTerm{}, noEnv, &out, &errw); code != 0 || errw.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errw.String())
	}
	if e := oneObject(t, out.String()); !e.OK || e.Data == nil || e.Error != nil {
		t.Fatalf("%+v", e)
	}
	o := contractRun()
	o.Exit, o.Error = 4, clicontract.NewError("T-FAIL-ON", "use.fail_rate = 1/3 (33%), over max 20%", "--fail-on use.fail_rate:max=20%")
	out.Reset()
	if code := emitContract(o, "json", false, contractTerm{}, noEnv, &out, &errw); code != 4 || errw.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errw.String())
	}
	if e := oneObject(t, out.String()); e.OK || e.Data == nil || e.Error == nil || e.Error.Code != "T-FAIL-ON" || e.Exit != 4 {
		t.Fatalf("%+v", e)
	}
}

// A preflight failure leaves stdout empty and writes one sax.error.v1 document, data null, to
// stderr; its text goes to stderr too.
func TestEmitContractPreflight(t *testing.T) {
	e := clicontract.NewError("E-KEY-NOT-SET", "api.secret names VELLUMTIDE_TEST_KEY, which isn't set.", "sax.yaml:10:11 api.secret")
	o := contractPreflight([]string{"test", "use"}, e, clicontract.Header{Subject: "sax.yaml", Est: clicontract.Free()},
		[]clicontract.NotTested{{What: "everything", Why: "refused before any run started"}}, nil)
	var out, errw bytes.Buffer
	if code := emitContract(o, "json", false, contractTerm{}, noEnv, &out, &errw); code != 1 || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	env := oneObject(t, errw.String())
	if env.Schema != clicontract.SchemaError || env.Data != nil || env.Error == nil || env.Error.Code != "E-KEY-NOT-SET" || env.Command != "sax test use" {
		t.Fatalf("%+v", env)
	}
	errw.Reset()
	if code := emitContract(o, "text", false, contractTerm{terminal: true}, noEnv, &out, &errw); code != 1 || out.Len() != 0 {
		t.Fatalf("text: exit %d, stdout %q", code, out.String())
	}
	if s := errw.String(); !strings.Contains(s, "E-KEY-NOT-SET") || strings.Contains(s, "\x1b[") {
		t.Fatalf("a preflight's text is on stderr, uncolored:\n%s", s)
	}
}

// Text is colored only on a terminal with NO_COLOR unset; -v adds the facts below their row.
func TestEmitContractText(t *testing.T) {
	for _, c := range []struct {
		term    contractTerm
		noColor string
		color   bool
	}{{contractTerm{}, "", false}, {contractTerm{terminal: true}, "", true}, {contractTerm{terminal: true}, "1", false}} {
		var out, errw bytes.Buffer
		env := func(k string) string {
			if k == "NO_COLOR" {
				return c.noColor
			}
			return ""
		}
		if code := emitContract(contractRun(), "text", false, c.term, env, &out, &errw); code != 0 || errw.Len() != 0 {
			t.Fatalf("exit %d, stderr %q", code, errw.String())
		}
		if got := strings.Contains(out.String(), "\x1b["); got != c.color {
			t.Errorf("%+v NO_COLOR=%q: color %v", c.term, c.noColor, got)
		}
		if strings.Contains(out.String(), "Bo Chen") {
			t.Errorf("compact prints a fact")
		}
	}
	var out bytes.Buffer
	emitContract(contractRun(), "text", true, contractTerm{}, noEnv, &out, &bytes.Buffer{})
	if !strings.Contains(out.String(), "\n    the reply names Bo Chen\n") {
		t.Errorf("-v doesn't print the fact below its row:\n%s", out.String())
	}
}

// An output that breaks the contract is never printed: a number for --max-usd in next.
func TestEmitContractRefusesABrokenOutput(t *testing.T) {
	o := contractRun()
	o.Next[0].Command = "sax test use --full --max-usd 26"
	var out, errw bytes.Buffer
	if code := emitContract(o, "json", false, contractTerm{}, noEnv, &out, &errw); code != 1 || out.Len() != 0 || !strings.Contains(errw.String(), "<cap>") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errw.String())
	}
}

// stdoutTerm: a pipe isn't a terminal, and COLUMNS counts only on one.
func TestStdoutTerm(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if got := stdoutTerm(w, func(string) string { return "80" }); got.terminal || got.width != 0 {
		t.Fatalf("a pipe: %+v", got)
	}
	if got := stdoutTerm(&bytes.Buffer{}, func(string) string { return "80" }); got.terminal {
		t.Fatalf("a buffer: %+v", got)
	}
}

// A broken output still says the command's error and keeps its exit code; a preflight with no
// estimate set is free, not broken.
func TestEmitContractBrokenKeepsTheExit(t *testing.T) {
	o := contractRun()
	o.Exit, o.Error = 4, clicontract.NewError("T-FAIL-ON", "use.fail_rate over max", "")
	o.Next[0].Command = "sax test use --max-usd 26"
	var out, errw bytes.Buffer
	if code := emitContract(o, "json", false, contractTerm{}, noEnv, &out, &errw); code != 4 || out.Len() != 0 || !strings.Contains(errw.String(), "T-FAIL-ON") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errw.String())
	}
	p := contractPreflight([]string{"test"}, clicontract.NewError("U-FLAG", "--nope isn't a flag", ""), clicontract.Header{Subject: "sax.yaml"}, nil, nil)
	if code := emitContract(p, "json", false, contractTerm{}, noEnv, &out, &errw); code != 2 {
		t.Fatalf("a preflight without an estimate: exit %d, stderr %q", code, errw.String())
	}
}

// Under a parent's SAX_REFUSAL_FILE the record goes to the parent's file, untouched.
func TestWithRefusalFileUnderAParent(t *testing.T) {
	parent := t.TempDir() + "/refusal.json"
	t.Setenv(refusal.EnvVar, parent)
	code, rec, err := withRefusalFile(func() int {
		if err := refusal.Write(os.Getenv, refusal.Record{Kind: refusal.KindCap, Code: "R-CAP", Notice: "the cap is $0"}); err != nil {
			t.Fatal(err)
		}
		return 3
	})
	if err != nil || code != 3 || rec != nil || os.Getenv(refusal.EnvVar) != parent {
		t.Fatalf("code %d, record %+v, %v", code, rec, err)
	}
	if r, ok, err := refusal.Read(parent); !ok || err != nil || r.Code != "R-CAP" {
		t.Fatalf("the parent's file: %+v %v %v", r, ok, err)
	}
}

// withRefusalFile hands a refusal site's record back, and puts SAX_REFUSAL_FILE back after;
// without a refusal there is no record.
func TestWithRefusalFile(t *testing.T) {
	t.Setenv(refusal.EnvVar, "")
	os.Unsetenv(refusal.EnvVar)
	code, rec, err := withRefusalFile(func() int {
		if err := refusal.Write(os.Getenv, refusal.Record{Kind: refusal.KindSpend, Code: "R-APPROVAL", Notice: "est $4.76 is over the cap of $2.00",
			RequiredFlags: []string{"--max-usd <cap>"}}); err != nil {
			t.Fatal(err)
		}
		return 2
	})
	if err != nil || code != 2 || rec == nil || rec.Kind != refusal.KindSpend || rec.Notice == "" {
		t.Fatalf("code %d, record %+v, %v", code, rec, err)
	}
	if _, set := os.LookupEnv(refusal.EnvVar); set {
		t.Fatalf("%s left set", refusal.EnvVar)
	}
	code, rec, err = withRefusalFile(func() int { return 0 })
	if err != nil || code != 0 || rec != nil {
		t.Fatalf("no refusal: code %d, record %+v, %v", code, rec, err)
	}
}
