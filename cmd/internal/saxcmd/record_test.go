package saxcmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/saxconfig"
)

// acmeConfig copies the acme-mail v2 example into a temporary folder and opens it.
func acmeConfig(t *testing.T) (*saxconfig.Config, string) {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, "../../../examples/v2/acme-mail", dir)
	c, err := saxconfig.Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, dir
}

// experience record runs live only with the approval code of the config as it is now.
func TestRecordNeedsApproval(t *testing.T) {
	c, _ := acmeConfig(t)
	code := ApprovalCode(c)
	if len(code) != approvalLen {
		t.Fatalf("code %q", code)
	}
	for _, give := range []string{"", "000000000000", strings.ToUpper(code)} {
		var errb bytes.Buffer
		if got := recordApproved(c, &recordFlags{approve: &give}, &errb); got != 2 || strings.Contains(errb.String(), code) {
			t.Errorf("-approve %q: exit %d, %q (the refusal never shows the code)", give, got, errb.String())
		}
	}
	var errb bytes.Buffer
	if got := recordApproved(c, &recordFlags{approve: &code}, &errb); got != 0 {
		t.Fatalf("the right code: exit %d %s", got, errb.String())
	}
	v1, err := saxconfig.Open("../../../docs/check/config-suites-example.json", nil)
	if err != nil {
		t.Skip(err)
	}
	if got := recordApproved(v1, &recordFlags{approve: &code}, &errb); got != 2 {
		t.Error("a v1 config suite was recorded")
	}
}

// The generated include: a test per reference sample of a case the config has, under a header that marks it sax's;
// a file without the header is someone's own and never written over.
func TestWriteRecordedTests(t *testing.T) {
	c, dir := acmeConfig(t)
	samples := filepath.Join(dir, "samples")
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(samples, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(configv2.FolderName("ops/did-it-bounce")+".json", `{"format": 2, "given": [], "settled": {"state": "pass"}, "recorded": {"provenance": "reference", "case": "ops/did-it-bounce", "task_version": "task"}}`)
	write(configv2.FolderName("ops/gone")+".json", `{"format": 2, "settled": {"state": "pass"}, "recorded": {"provenance": "reference", "case": "ops/gone"}}`)
	write(configv2.FolderName("ops/did-it-bounce")+"-x.json", `{"format": 2, "settled": {"state": "pass"}, "recorded": {"provenance": "reference", "case": "ops/did-it-bounce"}}`)
	write("renamed.json", `{"format": 2, "settled": {"state": "pass"}, "recorded": {"provenance": "reference", "case": "ops/did-it-bounce"}}`)
	n, err := writeRecordedTests(c, dir, &bytes.Buffer{})
	if err != nil || n != 1 {
		t.Fatalf("writeRecordedTests = %d, %v", n, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, recordedTests))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{recordedHeader, "case: 'ops/did-it-bounce'", "wording: 'task'", "record_file: 'samples/" + configv2.FolderName("ops/did-it-bounce") + ".json'", "expect: {state: pass}"} {
		if !strings.Contains(got, want) {
			t.Errorf("recorded.yaml lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ops/gone") || strings.Contains(got, "renamed.json") {
		t.Error("a sample of a case the config doesn't have, or not under its case's name, got a test")
	}
	// Someone's own file is left alone.
	if err := os.WriteFile(filepath.Join(dir, recordedTests), []byte("tests: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := writeRecordedTests(c, dir, &bytes.Buffer{}); err == nil {
		t.Fatal("a hand-written recorded.yaml was written over")
	}
}

func TestBaselineAndReferenceWhy(t *testing.T) {
	ready := &rec.Record{Exercise: &rec.Exercise{Ran: true, ReadyAt: time.Second}}
	for name, c := range map[string]struct {
		v         verdict.Run
		r         *rec.Record
		err       error
		exercised bool
		want      string
	}{
		"ran":           {r: ready, exercised: true},
		"no record":     {want: "no record"},
		"error":         {err: errors.New("boom"), want: "didn't run"},
		"incomplete":    {r: &rec.Record{Incomplete: "x"}, want: "observed"},
		"never ready":   {r: &rec.Record{Exercise: &rec.Exercise{Failed: "the app didn't start", Log: []string{"Error: cannot find module"}}}, exercised: true, want: "V-EXERCISE-BASELINE"},
		"void":          {r: &rec.Record{Exercise: &rec.Exercise{Void: "proxy"}}, exercised: true, want: "sax's side"},
		"no exercise":   {r: &rec.Record{}, exercised: true, want: "didn't run"},
		"proving holds": {r: ready, exercised: true, v: verdict.Run{Assertions: []verdict.Assertion{{Description: "sent it", Applied: true, Holds: true, Pass: true, Proves: true}}}, want: "untouched starter"},
	} {
		if got := baselineWhy(c.v, c.r, c.err, c.exercised); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("baseline %s: %q, want %q", name, got, c.want)
		}
	}
	pass := verdict.Run{State: verdict.StatePass}
	if why := referenceWhy(pass, &rec.Record{}, nil); why != "" {
		t.Errorf("a passing reference: %q", why)
	}
	if why := referenceWhy(verdict.Run{State: verdict.StateFail, StateWhy: "x"}, &rec.Record{}, nil); !strings.Contains(why, "settled fail") {
		t.Errorf("a failing reference: %q", why)
	}
	void := verdict.Run{State: verdict.StatePass, Faults: []verdict.Fault{{Effect: verdict.FaultVoid, Kind: "infra", Subkind: "proxy"}}}
	if why := referenceWhy(void, &rec.Record{}, nil); !strings.Contains(why, "fault") {
		t.Errorf("a voided reference: %q", why)
	}
}

// The approval binds sax.lock too: a lock written after the code was read changes it.
func TestApprovalBindsLock(t *testing.T) {
	c, dir := acmeConfig(t)
	before := ApprovalCode(c)
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c2, err := saxconfig.Open(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if ApprovalCode(c2) == before {
		t.Fatal("a new sax.lock left the approval code as it was")
	}
}

// experience record with -allow-live needs the live-key notice's code, as validate -live does.
func TestRecordLiveNotice(t *testing.T) {
	_, dir := acmeConfig(t)
	cfg := filepath.Join(dir, "sax.yaml")
	b, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(b, []byte("class: test"), []byte("class: live"), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := saxconfig.Open(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	l := parseCommand("record", []string{"-allow-live", "-approve", "x"})
	var errb bytes.Buffer
	if _, code := suiteLive(c.Suite, l, false, &errb); code == 0 {
		t.Fatalf("a live key recorded without the notice's code: %s", errb.String())
	}
}
