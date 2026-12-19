package saxcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/spendplan"
)

// refusalPath points SAX_REFUSAL_FILE at a new file for the test.
func refusalPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refusal.json")
	t.Setenv(refusal.EnvVar, path)
	return path
}

// readRefusal reads the record at path, removing it for the next case.
func readRefusal(t *testing.T, path string) (refusal.Record, bool) {
	t.Helper()
	r, ok, err := refusal.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	return r, ok
}

// A live key's refusal writes the notice as printed, its code with it (the person reads it there,
// as today), answered with -allow-live -live-notice <code>; the estimate's notice, and a command
// given its own code, write none. What is printed and the exit are the same with the file unset.
func TestLiveNoticeRecord(t *testing.T) {
	cfg := liveConfig(t)
	n := noticeFor(t, cfg, 4)
	for _, tc := range []struct {
		name                     string
		allow                    bool
		given                    string
		refuse, estimate, record bool
	}{
		{"no -allow-live", false, "", true, false, true},
		{"no code", true, "", true, false, true},
		{"another code", true, "0badc0de", true, false, true},
		{"its code", true, n.Code, true, false, false},
		{"the estimate", false, "", true, true, false},
	} {
		path := refusalPath(t)
		var errb bytes.Buffer
		code := checkLive(n, true, tc.allow, tc.given, tc.refuse, tc.estimate, &errb)
		r, ok := readRefusal(t, path)
		t.Setenv(refusal.EnvVar, "")
		var plain bytes.Buffer
		if code2 := checkLive(n, true, tc.allow, tc.given, tc.refuse, tc.estimate, &plain); code2 != code || plain.String() != errb.String() {
			t.Errorf("%s: unset, exit %d and %q; set, exit %d and %q", tc.name, code2, plain.String(), code, errb.String())
		}
		if ok != tc.record {
			t.Errorf("%s: record %v, want %v", tc.name, ok, tc.record)
			continue
		}
		if !ok {
			continue
		}
		if code != 2 || r.Kind != refusal.KindLiveNotice || r.Code != "R-LIVE" || r.Notice != errb.String() || r.NoticeHash != n.Code ||
			!reflect.DeepEqual(r.Codes, []string{n.Code}) || !reflect.DeepEqual(r.RequiredFlags, []string{"-allow-live", "-live-notice <code>"}) ||
			!strings.Contains(r.Notice, "-allow-live -live-notice "+n.Code) {
			t.Errorf("%s: exit %d, %+v", tc.name, code, r)
		}
	}
}

// config record's refusal writes the approval code's record with no code anywhere in it: the flag
// with its placeholder, the notice as printed (which never shows the code).
func TestRecordApprovalRecord(t *testing.T) {
	c, _ := acmeConfig(t)
	code := ApprovalCode(c)
	path := refusalPath(t)
	for _, give := range []string{"", "000000000000", strings.ToUpper(code)} {
		var errb bytes.Buffer
		if got := recordApproved(c, &recordFlags{approve: &give}, &errb); got != 2 {
			t.Fatalf("-approve %q: exit %d", give, got)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(code)) || bytes.Contains(bytes.ToLower(raw), []byte(strings.ToLower(code))) {
			t.Errorf("-approve %q: the record holds the code: %s", give, raw)
		}
		r, ok := readRefusal(t, path)
		if !ok || r.Kind != refusal.KindApprovalCode || r.Code != "R-APPROVAL" || r.Notice != errb.String() || len(r.Codes) != 0 ||
			!reflect.DeepEqual(r.RequiredFlags, []string{"-approve <code>"}) || r.NoticeHash != "" {
			t.Errorf("-approve %q: %+v (%v)", give, r, ok)
		}
	}
	var errb bytes.Buffer
	if got := recordApproved(c, &recordFlags{approve: &code}, &errb); got != 0 {
		t.Fatalf("the right code: exit %d %s", got, errb.String())
	}
	if _, ok := readRefusal(t, path); ok {
		t.Error("the right code wrote a record")
	}
}

// sax-check's own estimate over -max-usd writes the spend question's record (exit 3, as before):
// the refusal as printed, answered with -yes or a higher cap, with the estimate and the cap.
// -max-usd 0 writes a hard cap's.
func TestAgentRunsRefusalRecord(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	fakeChild(t, t.TempDir(), 0)
	path := refusalPath(t)
	o := options{config: examplePath, runDir: t.TempDir(), harness: "claude-code", n: 1, maxUSD: 0.01}
	var errb bytes.Buffer
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), &errb); code != 3 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	r, ok := readRefusal(t, path)
	if !ok || r.Kind != refusal.KindSpend || r.Code != "R-APPROVAL" || !strings.HasPrefix(r.Notice, "refused: the estimate (") ||
		!strings.Contains(errb.String(), r.Notice) || !reflect.DeepEqual(r.RequiredFlags, []string{"-yes", "--max-usd <cap>"}) ||
		r.Est == nil || *r.Est.USD <= 0.01 || r.CapUSD == nil || *r.CapUSD != 0.01 {
		t.Errorf("%+v (%v)\n%s", r, ok, errb.String())
	}
	t.Setenv(refusal.EnvVar, "")
	var plain bytes.Buffer
	o.runDir = t.TempDir()
	if code := agentRuns(context.Background(), c, o, modeKeyless, nil, newBuilder(c, modeKeyless), &plain); code != 3 || plain.String() != errb.String() {
		t.Errorf("unset: exit %d, %q; set: %q", code, plain.String(), errb.String())
	}
	t.Setenv(refusal.EnvVar, path)
	o.maxUSD, o.runDir = 0, t.TempDir()
	b := newBuilder(c, modeKeyless)
	agentRuns(context.Background(), c, o, modeKeyless, nil, b, &errb)
	if r, ok := readRefusal(t, path); !ok || r.Kind != refusal.KindCap || r.Code != "R-CAP" || b.exitCode() != 3 {
		t.Errorf("-max-usd 0: %+v (%v), exit %d", r, ok, b.exitCode())
	}
}

// A plan's money is a hard cap's record (exit 3); its hard stops (exit 2) write none. Under a
// plan, sax-check's own estimate over the plan's cap is a hard cap's record too.
func TestPlanRefusalRecord(t *testing.T) {
	path := refusalPath(t)
	if code := planExit(&spendplan.Refused{Cap: true, Msg: "the plan's $5.00 is spent or held"}); code != 3 {
		t.Errorf("exit %d", code)
	}
	if r, ok := readRefusal(t, path); !ok || r.Kind != refusal.KindCap || r.Code != "R-CAP" || r.Notice != "the plan's $5.00 is spent or held" {
		t.Errorf("%+v (%v)", r, ok)
	}
	if code := planExit(&spendplan.Refused{Msg: "-yes under a plan"}); code != 2 {
		t.Errorf("exit %d", code)
	}
	if _, ok := readRefusal(t, path); ok {
		t.Error("a hard stop wrote a record")
	}
	if r := estimateRefusal("refused: x\n", 3, 2, true); r.Kind != refusal.KindCap || r.Code != "R-CAP" || len(r.RequiredFlags) != 0 || r.Check() != nil {
		t.Errorf("planned: %+v", r)
	}
}

// -max-usd reached before a step (capReached), and a crawl stopped for spend (failedSpend), write a
// hard cap's record, their notice what was said.
func TestCapReachedAndCrawlRecords(t *testing.T) {
	path := refusalPath(t)
	var said []string
	capReached(func(m string) { said = append(said, m) }, "-max-usd reached ($2.00 spent): pick not run", 2)
	if r, ok := readRefusal(t, path); !ok || r.Kind != refusal.KindCap || r.Notice != said[0] || r.CapUSD == nil || *r.CapUSD != 2 {
		t.Errorf("capReached: %+v (%v)", r, ok)
	}
	var errb bytes.Buffer
	if code := failedSpend(&crawl.Evidence{Stopped: "spend"}, &errb); code != 3 {
		t.Fatalf("exit %d", code)
	}
	if r, ok := readRefusal(t, path); !ok || r.Kind != refusal.KindCap || r.Notice+"\n" != errb.String() {
		t.Errorf("crawl: %+v (%v) %q", r, ok, errb.String())
	}
	if code := failedSpend(&crawl.Evidence{}, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if _, ok := readRefusal(t, path); ok {
		t.Error("a failed crawl not stopped for spend wrote a record")
	}
}
