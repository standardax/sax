package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// liveConfig is the example vendor.json with its credential marked live, mutated further by more.
func liveConfig(t *testing.T, more ...func(m map[string]any)) string {
	return writeConfig(t, func(m map[string]any) {
		m["credential"].(map[string]any)["live"] = true
		for _, f := range more {
			f(m)
		}
	})
}

func runCheck(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func noticeFor(t *testing.T, cfg string, maxUSD float64) LiveNotice {
	t.Helper()
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n, ok := liveNoticeOf(keyedSuite(c, cfg), maxUSD, true)
	if !ok {
		t.Fatal("no notice for a live credential")
	}
	return n
}

// The free keyed estimate needs no -allow-live: it prints the notice (hosts, guards, cap and the
// code), and -json carries it as live_notice.
func TestLiveEstimateNeedsNoAllowLive(t *testing.T) {
	cfg := liveConfig(t)
	t.Setenv("ACME_TEST_KEY", "acme_sk_live_value_never_shown_0123456789")
	code, out, errs := runCheck("-config", cfg, "-keyed", "-harness", "claude-code", "-estimate-only", "-max-usd", "4")
	if code != 0 || !strings.Contains(out, "estimate about") {
		t.Fatalf("exit %d:\n%s%s", code, out, errs)
	}
	n := noticeFor(t, cfg, 4)
	for _, want := range []string{"LIVE KEY NOTICE", "read from ACME_TEST_KEY", "used on api.acme.example/*", "guard account endpoints",
		"model spend cap: $4.00", "-allow-live -live-notice " + n.Code} {
		if !strings.Contains(errs, want) {
			t.Errorf("the notice lacks %q:\n%s", want, errs)
		}
	}
	if strings.Contains(out+errs, "never_shown") {
		t.Error("the notice holds the key's value")
	}
	code, out, errs = runCheck("-config", cfg, "-keyed", "-harness", "claude-code", "-estimate-only", "-max-usd", "4", "-json")
	var est estimateOutput
	if code != 0 || json.Unmarshal([]byte(out), &est) != nil || est.LiveNotice == nil || est.LiveNotice.Code != n.Code {
		t.Fatalf("-json: exit %d: %s%s", code, out, errs)
	}
	// A test key has no notice.
	code, out, errs = runCheck("-config", writeConfig(t, func(map[string]any) {}), "-keyed", "-harness", "claude-code", "-estimate-only", "-json")
	if code != 0 || strings.Contains(out+errs, "live_notice") || strings.Contains(errs, "LIVE KEY") {
		t.Errorf("a test key: exit %d: %s%s", code, out, errs)
	}
}

// A keyed command with a live credential refuses (exit 2, printing the notice) without
// -allow-live, with -allow-live and no code, and with another command's code; with its own code
// it goes on, saying what it uses.
func TestLiveRunNeedsTheNotice(t *testing.T) {
	cfg := liveConfig(t)
	n := noticeFor(t, cfg, 4)
	base := []string{"-config", cfg, "-keyed", "-harness", "claude-code", "-max-usd", "4", "-sax-dir", filepath.Join(t.TempDir(), "nothing")}
	for _, tc := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"no -allow-live", nil, "needs -allow-live"},
		{"no code", []string{"-allow-live"}, "-allow-live needs -live-notice " + n.Code},
		{"empty code", []string{"-allow-live", "-live-notice", ""}, "isn't this command's"},
		{"another cap's code", []string{"-allow-live", "-live-notice", noticeFor(t, cfg, 5).Code}, "isn't this command's"},
		{"the estimate, with -allow-live and no code", []string{"-allow-live", "-estimate-only"}, "-allow-live needs -live-notice"},
	} {
		code, out, errs := runCheck(append(slices.Clone(base), tc.extra...)...)
		if code != 2 || !strings.Contains(errs, tc.want) || !strings.Contains(errs, "It runs only with -allow-live -live-notice "+n.Code) {
			t.Errorf("%s: exit %d:\n%s%s", tc.name, code, out, errs)
		}
	}
	// Its own code: past the guard (the missing -sax-dir stops it next), the notice said as it starts.
	code, out, errs := runCheck(append(slices.Clone(base), "-allow-live", "-live-notice", n.Code)...)
	if code != 2 || !strings.Contains(errs, "LIVE KEY NOTICE "+n.Code+": this command uses") || strings.Contains(errs, "It runs only with") {
		t.Errorf("its own code: exit %d:\n%s%s", code, out, errs)
	}
	// -live-notice is for -allow-live.
	if code, _, errs := runCheck("-config", cfg, "-keyed", "-live-notice", n.Code, "-estimate-only"); code != 2 || !strings.Contains(errs, "goes with -allow-live") {
		t.Errorf("-live-notice alone: exit %d: %s", code, errs)
	}
}

// The code changes with each fact the notice states (the secret's reference, a host, a guard, the
// cap) and nothing else (a pick prompt).
func TestLiveNoticeCodeFacts(t *testing.T) {
	code := func(maxUSD float64, f func(m map[string]any)) string {
		return noticeFor(t, liveConfig(t, f), maxUSD).Code
	}
	same := func(map[string]any) {}
	base := code(4, same)
	if code(4, same) != base || code(4.001, same) != base {
		t.Error("the code isn't stable")
	}
	changed := map[string]string{
		"cap":    code(5, same),
		"secret": code(4, func(m map[string]any) { m["credential"].(map[string]any)["secret"] = "op://vault/acme/live" }),
		"host": code(4, func(m map[string]any) {
			m["api"].(map[string]any)["hosts"] = []string{"api.acme.example", "billing.acme.example"}
		}),
		"guard": code(4, func(m map[string]any) {
			m["guards"].([]any)[0].(map[string]any)["method"] = "DELETE"
		}),
		"no guards": code(4, func(m map[string]any) { delete(m, "guards") }),
	}
	for what, c := range changed {
		if c == base {
			t.Errorf("a changed %s keeps the code", what)
		}
	}
	if code(4, func(m map[string]any) { m["pick"].(map[string]any)["runs"] = 7 }) != base {
		t.Error("a pick change, which the notice doesn't state, changed the code")
	}
	if n := noticeFor(t, liveConfig(t, func(m map[string]any) { delete(m, "guards") }), 4); !slices.Contains(n.Facts, "guards: none") {
		t.Errorf("no guards isn't stated: %v", n.Facts)
	}
}

// sax-check's own keyed step gets the code of what's left of the cap, which the step checks again
// against vendor.json as it reads it then; a step with -allow-live and no code refuses.
func TestLiveStepChecksAgain(t *testing.T) {
	cfg := liveConfig(t)
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stepSuite := buildSuite(c, filepath.Dir(cfg), t.TempDir(), modeKeyed)
	left := noticeFor(t, cfg, 3.37)
	args := []string{"run", "-allow-live", "-max-usd", "3.37", "-live-notice", left.Code, "-yes"}
	var errb bytes.Buffer
	out, code := suiteLive(stepSuite, lineOf(args), true, &errb)
	if code != 0 || slices.Contains(out, "-live-notice") || slices.Contains(out, left.Code) {
		t.Fatalf("its own code: exit %d %v: %s", code, out, errb.String())
	}
	for _, bad := range [][]string{
		{"run", "-allow-live", "-max-usd", "3.37", "-yes"},
		{"run", "-allow-live", "-max-usd", "9", "-live-notice", left.Code},
		{"run", "-allow-live", "-max-usd", "3.37", "-live-notice", left.Code, "-live-notice", left.Code},
		{"run", "-max-usd", "3.37"},
	} {
		errb.Reset()
		if _, code := suiteLive(stepSuite, lineOf(bad), true, &errb); code != 2 {
			t.Errorf("%v: exit %d: %s", bad, code, errb.String())
		}
	}
	// vendor.json changed since the notice (another host): the same code refuses.
	changed := liveConfig(t, func(m map[string]any) {
		m["api"].(map[string]any)["hosts"] = []string{"api.acme.example", "x.acme.example"}
	})
	c2, err := LoadConfig(changed)
	if err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if _, code := suiteLive(buildSuite(c2, filepath.Dir(changed), ".", modeKeyed), lineOf(args), true, &errb); code != 2 {
		t.Errorf("a changed config ran on the old code: %s", errb.String())
	}
}

// sax-check suite reads -allow-live wherever sax.Main could: an estimate or help with -allow-live
// still needs the code (so a flag parsed differently can't skip it), and an estimate without it
// prints the notice; validate -live's notice has no cap; commands that use no key pass.
func TestSuiteLive(t *testing.T) {
	cfg := liveConfig(t)
	c, err := LoadConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := keyedSuite(c, cfg)
	n := noticeFor(t, cfg, suiteDefaultBudgetUSD)
	var errb bytes.Buffer
	check := func(cmd string, args []string, refuse bool) int {
		errb.Reset()
		_, code := suiteLive(s, parseCommand(cmd, args), refuse, &errb)
		return code
	}
	for _, args := range [][]string{
		{"-case", "use/a", "-allow-live", "-estimate-only"},
		{"-run-dir", "-estimate-only", "-allow-live"},
		{"-allow-live=true", "--", "-live-notice", n.Code},
		{"-live-notice", n.Code},
	} {
		if code := check("run", args, false); code != 2 {
			t.Errorf("run %v: exit %d", args, code)
		}
	}
	// After a positional argument run reads no flag: -allow-live and -h there are arguments, so
	// the command runs without -allow-live (sax.Main refuses the live cases; a keyed run refuses).
	if code := check("run", []string{"-case", "use/a", "x", "-allow-live", "-h"}, false); code != 0 {
		t.Errorf("-allow-live after a positional argument: exit %d", code)
	}
	if code := check("run", []string{"-case", "use/a", "x", "-allow-live", "-h"}, true); code != 2 {
		t.Errorf("a keyed run with -allow-live after a positional argument: exit %d", code)
	}
	if code := check("run", []string{"-allow-live", "-live-notice", n.Code}, true); code != 0 || !strings.Contains(errb.String(), "this command uses") {
		t.Errorf("the default cap's code: exit %d: %s", code, errb.String())
	}
	if code := check("fix", []string{"-estimate-only"}, true); code != 0 || !strings.Contains(errb.String(), "-live-notice "+n.Code) {
		t.Errorf("an estimate: exit %d: %s", code, errb.String())
	}
	if code := check("run", nil, true); code != 2 {
		t.Errorf("a keyed run without -allow-live: exit %d", code)
	}
	if code := check("run", nil, false); code != 0 {
		t.Errorf("a config suite's run without -allow-live (sax.Main refuses its live cases): exit %d", code)
	}
	v, _ := liveNoticeOf(s, 0, false)
	if code := check("validate", []string{"-live", "-allow-live", "-live-notice", v.Code}, true); code != 0 || !strings.Contains(errb.String(), "no agent runs") {
		t.Errorf("validate -live: exit %d: %s", code, errb.String())
	}
	if code := check("validate", []string{"-live", "-allow-live", "-live-notice", n.Code}, true); code != 2 {
		t.Errorf("validate -live on a run's code: exit %d", code)
	}
	for _, cmd := range []string{"report", "pick", "manifest"} {
		if code := check(cmd, []string{"-allow-live"}, true); code != 0 {
			t.Errorf("%s uses no key: exit %d: %s", cmd, code, errb.String())
		}
	}
}

// A config suite's notice states each live credential as the manifest does, and only the guards
// every case using one has: none when one of them sets its own empty list. sax-check suite -mode
// cases refuses -allow-live without the code.
func TestCasesLiveNotice(t *testing.T) {
	b, err := os.ReadFile("../../../examples/config/vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	write := func(live ...string) string {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		for _, cr := range m["credentials"].([]any) {
			if cm := cr.(map[string]any); slices.Contains(live, cm["name"].(string)) {
				cm["live"] = true
			}
		}
		out, _ := json.Marshal(m)
		p := filepath.Join(t.TempDir(), "vendor.json")
		if err := os.WriteFile(p, out, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	notice := func(cfg string) (LiveNotice, bool) {
		s, err := liveSuite(cfg, modeCases)
		if err != nil {
			t.Fatal(err)
		}
		return liveNoticeOf(s, 2, true)
	}
	if _, ok := notice(write()); ok {
		t.Error("a notice with no live credential")
	}
	pay := write("acme-pay")
	n, ok := notice(pay)
	facts := strings.Join(n.Facts, "\n")
	if !ok || !strings.HasPrefix(n.Facts[0], "credential acme-pay: ") || !strings.Contains(facts, "ACME_PAY_TEST_KEY") ||
		!strings.Contains(facts, "guard refunds: ") || strings.Contains(facts, "acme-post") {
		t.Errorf("acme-pay live: %q", n.Facts)
	}
	if n, _ := notice(write("acme-pay", "acme-post")); !slices.Contains(n.Facts, "guards: none") || slices.ContainsFunc(n.Facts, func(f string) bool { return strings.HasPrefix(f, "guard ") }) {
		t.Errorf("a live case without guards: %q", n.Facts)
	}
	var out, errb bytes.Buffer
	if code := runLiveNoticeCmd([]string{"-config", pay, "-mode", modeCases, "-max-usd", "2"}, &out, &errb); code != 0 || !strings.Contains(out.String(), n.Code) {
		t.Errorf("live-notice: exit %d: %s%s", code, out.String(), errb.String())
	}
	errb.Reset()
	if code := runSuiteCmd(context.Background(), []string{"-mode", "cases", "-config", pay, "--", "run", "-case", "use/checkout", "-allow-live", "-max-usd", "2", "-estimate-only"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "-allow-live needs -live-notice "+n.Code) {
		t.Errorf("suite -mode cases: exit %d: %s", code, errb.String())
	}
}
