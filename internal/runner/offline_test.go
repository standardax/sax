package runner

import (
	"context"
	"fmt"
	"github.com/standardax/sax/internal/detect"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

func TestParseChecks(t *testing.T) {
	in := `{"check":"order saved","ok":true,"detail":"orders/BS-1043.json"}
not json
{"ok":true}

` + "  " + `{"check":"status","ok":false,"detail":"PENDING"}` + "  \n" + // surrounding spaces are trimmed
		`{"check":"bare","ok":true}`
	got, unread := parseChecks([]byte(in))
	want := []rec.Check{{Name: "order saved", OK: true, Detail: "orders/BS-1043.json"}, {Name: "status", Detail: "PENDING"}, {Name: "bare", OK: true}}
	if !reflect.DeepEqual(got, want) || unread != "" {
		t.Fatalf("checks %+v, unread %q", got, unread)
	}
	if got, unread := parseChecks(nil); got != nil || unread != "" {
		t.Fatal("no file, no checks")
	}
	// sax-grade's markers: each check answers one, in parallel calls too; one left unanswered (a
	// call that wrote no check) makes the checks unread.
	m := checkMarker + "\n"
	if got, unread := parseChecks([]byte(m + m + `{"check":"a","ok":true}` + "\n" + `{"check":"b","ok":true}` + "\n")); len(got) != 2 || unread != "" {
		t.Errorf("two calls answered: %+v %q", got, unread)
	}
	if got, unread := parseChecks([]byte(m + `{"check":"a","ok":true}` + "\n" + m)); len(got) != 1 || !strings.Contains(unread, "1 sax-grade call(s) wrote no check") {
		t.Errorf("one call unanswered: %+v %q", got, unread)
	}
}

func checkOK(checks []rec.Check, name string) bool {
	for _, c := range checks {
		if c.Name == name {
			return c.OK
		}
	}
	return false
}

// offlineRun is a saved run folder with workspace and home snapshots.
func offlineRun(t *testing.T) (string, *rec.Record) {
	dir := t.TempDir()
	for _, f := range []struct{ path, body string }{
		{"snap/work/app/main.js", "console.log(1)\n"},
		{"snap/home/.claude/settings.json", "{}\n"},
		{"grading/check.sh", "#!/bin/sh\n"},
		{"lib/common.sh", "#!/bin/sh\n"},
	} {
		p := filepath.Join(dir, f.path)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(f.body), 0o644)
	}
	return dir, &rec.Record{Case: "x/off", RunID: "run1", Workspace: "snap/work", Home: "snap/home",
		Placeholders: map[string]string{"api/key": "pk_test_placeholder01", "hook/secret": ""}}
}

var (
	offAPI  = CredentialSpec{Name: "api", Flow: FlowStatic, Secrets: map[string]string{"key": "API_KEY_REAL"}, AgentEnv: map[string]string{"key": "API_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	offHook = CredentialSpec{Name: "hook", Flow: FlowSigning, Secrets: map[string]string{"secret": "HOOK_SECRET_REAL"}, AgentEnv: map[string]string{"secret": "HOOK_SECRET"}}
)

// savedOffline is offline Exec over a saved run of a case with creds and World.Env env.
func savedOffline(dir string, r *rec.Record, env map[string]string, l *Launcher, creds ...CredentialSpec) *Offline {
	return NewOffline(context.Background(), OfflineConfig{RunDir: dir, Record: r, CaseID: "x/off", Image: "img", WorkDir: "/work",
		Credentials: creds, CredEnv: SavedCredEnv(r, creds, nil), Launcher: l,
		RenderEnv: func(TemplateContext) (map[string]string, error) { return env, nil }})
}

func TestOfflineExec(t *testing.T) {
	dir, r := offlineRun(t)
	// A record from before run_date: its date is its start's, in UTC, never today's.
	r.Started = time.Date(2020, 4, 30, 22, 0, 0, 0, time.FixedZone("EDT", -4*3600))
	t.Setenv("HOOK_SECRET_REAL", "whsec_realvalue_123456")

	var got OfflineSpec
	calls := 0
	l := &Launcher{Offline: func(ctx context.Context, spec OfflineSpec) (ExecOutput, error) {
		calls++
		got = spec
		// The command may change its copy; the snapshots must not change.
		os.WriteFile(filepath.Join(spec.Workspace, "app", "main.js"), []byte("changed"), 0o644)
		var out string
		for _, m := range spec.Mounts {
			if m.Container == "/opt/sax/out" {
				out = m.Host
			}
		}
		os.WriteFile(filepath.Join(out, "checks.jsonl"), []byte(`{"check":"renders","ok":true}`+"\n"), 0o644)
		return ExecOutput{ExitCode: 0, Stdout: []byte("ok\n")}, nil
	}}

	creds := []CredentialSpec{offAPI, offHook}
	off := NewOffline(context.Background(), OfflineConfig{RunDir: dir, Record: r, CaseID: "x/off", Image: "sax/claude-code:test",
		WorkDir: "/work/app", SuiteDir: dir, Grading: "grading", ReferenceLib: "lib", Credentials: creds,
		CredEnv: SavedCredEnv(r, creds, nil), Launcher: l,
		RenderEnv: func(tc TemplateContext) (map[string]string, error) {
			return map[string]string{"MODE": "test", "DAY": tc.RunDate}, nil
		}})
	spec := ExecSpec{Argv: []string{"node", "/grading/render.js"}, Env: map[string]string{"EXTRA": "1"}, Stdin: "in", Creds: []string{"api", "hook"}}
	res := off.Exec(spec)
	if res.ExitCode != 0 || res.Stdout != "ok\n" || !checkOK(res.Checks, "renders") || res.Note != "" {
		t.Fatalf("result %+v", res)
	}
	if got.Image != "sax/claude-code:test" || got.Dir != "/work/app" || string(got.Stdin) != "in" ||
		!reflect.DeepEqual(got.Argv, []string{"node", "/grading/render.js"}) {
		t.Fatalf("spec %+v", got)
	}
	e := got.Env
	if e["SAX_CHECKS"] != "/opt/sax/out/checks.jsonl" || !strings.HasPrefix(e["PATH"], "/opt/sax/bin:") || e["EXTRA"] != "1" ||
		e["MODE"] != "test" || e["SAX_RUN_ID"] != "run1" || e["SAX_RUN_DATE"] != "2020-05-01" || e["DAY"] != "2020-05-01" || e["API_KEY"] != "pk_test_placeholder01" ||
		e["HOOK_SECRET"] != "whsec_realvalue_123456" || e["NODE_USE_ENV_PROXY"] != "1" {
		t.Fatalf("env %v", e)
	}
	mounts := map[string]Mount{}
	for _, m := range got.Mounts {
		mounts[m.Container] = m
	}
	if m := mounts["/grading"]; !m.ReadOnly || m.Host != filepath.Join(dir, "grading") {
		t.Fatalf("/grading mount %+v", m)
	}
	if m := mounts["/reference-lib"]; !m.ReadOnly || m.Host != filepath.Join(dir, "lib") {
		t.Fatalf("/reference-lib mount %+v", m)
	}
	if m := mounts["/opt/sax/bin"]; !m.ReadOnly {
		t.Fatalf("/opt/sax/bin mount %+v", m)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "snap/work/app/main.js")); string(b) != "console.log(1)\n" {
		t.Fatalf("the snapshot changed: %q", b)
	}
	// The temporary copy is gone.
	if m, _ := filepath.Glob(filepath.Join(dir, ".exec-*")); len(m) != 0 {
		t.Fatalf("left behind: %v", m)
	}
	// Reaching the same Exec again doesn't run it again.
	off.Exec(spec)
	if calls != 1 {
		t.Fatalf("ran %d times", calls)
	}
	// Without its Signing secret in the environment, a re-judged run's Exec fails with a note.
	t.Setenv("HOOK_SECRET_REAL", "")
	res = off.Exec(ExecSpec{Argv: []string{"true"}, Creds: []string{"hook"}})
	if res.ExitCode != -1 || !strings.Contains(res.Stderr, "HOOK_SECRET_REAL is not set") ||
		!strings.HasPrefix(res.Note, "Exec `true`: ") || !strings.Contains(res.Note, "HOOK_SECRET_REAL") {
		t.Fatalf("missing secret: %+v", res)
	}
	// A placeholder credential alone needs no secret; fresh placeholders differ from the session's.
	off.Exec(ExecSpec{Argv: []string{"env"}, Creds: []string{"api"}, FreshPlaceholders: true})
	if got.Env["API_KEY"] == "pk_test_placeholder01" || len(got.Env["API_KEY"]) != len("pk_test_placeholder01") || !strings.HasPrefix(got.Env["API_KEY"], "pk_test_") {
		t.Fatalf("fresh placeholder %q", got.Env["API_KEY"])
	}
}

// fakeOffline stands in for the offline container, recording each spec it was asked to run.
func fakeOffline() (*Launcher, *[]OfflineSpec) {
	var specs []OfflineSpec
	return &Launcher{Offline: func(ctx context.Context, spec OfflineSpec) (ExecOutput, error) {
		specs = append(specs, spec)
		return ExecOutput{}, nil
	}}, &specs
}

// The cache is keyed on the resolved environment, hashed: fresh placeholders, or a Signing
// credential's real value that changed, run the command again; nothing is kept in clear.
func TestOfflineExecCacheKeyedOnEnv(t *testing.T) {
	dir, r := offlineRun(t)
	l, specs := fakeOffline()
	off := savedOffline(dir, r, nil, l, offAPI, offHook)
	env := func(creds string, fresh bool) ExecSpec {
		return ExecSpec{Argv: []string{"env"}, Creds: []string{creds}, FreshPlaceholders: fresh}
	}

	off.Exec(env("api", true))
	off.Exec(env("api", true))
	if len(*specs) != 2 {
		t.Fatalf("fresh placeholders reused a cached result: %d runs", len(*specs))
	}
	if a, b := (*specs)[0].Env["API_KEY"], (*specs)[1].Env["API_KEY"]; a == b || a == "pk_test_placeholder01" {
		t.Fatalf("fresh placeholders %q %q", a, b)
	}
	// The session's placeholders: run once, then cached.
	off.Exec(env("api", false))
	off.Exec(env("api", false))
	if len(*specs) != 3 {
		t.Fatalf("runs %d, want 3", len(*specs))
	}
	// A Signing credential's real value is part of the key.
	t.Setenv("HOOK_SECRET_REAL", "whsec_first_value_1")
	off.Exec(env("hook", false))
	off.Exec(env("hook", false))
	t.Setenv("HOOK_SECRET_REAL", "whsec_second_value_2")
	off.Exec(env("hook", false))
	if len(*specs) != 5 || (*specs)[4].Env["HOOK_SECRET"] != "whsec_second_value_2" {
		t.Fatalf("runs %d", len(*specs))
	}
	for k := range off.cache {
		for _, v := range []string{"pk_test_placeholder01", "whsec_first_value_1", "whsec_second_value_2", "API_KEY"} {
			if strings.Contains(k, v) {
				t.Fatalf("the cache key holds %s in clear: %s", v, k)
			}
		}
		if len(k) != 64 {
			t.Fatalf("the cache key isn't a sha256: %q", k)
		}
	}
}

// Offline Exec's environment: World.Env can't set what the sandbox's start refuses, nor HOME or
// SAX_CHECKS; an Exec's Env can override a credential's variable but not the runner's. PATH either
// may set, with sax-check's directory put first.
func TestOfflineExecEnv(t *testing.T) {
	dir, r := offlineRun(t)
	l, specs := fakeOffline()
	run := func(worldEnv map[string]string, s ExecSpec) ExecResult {
		s.Argv = []string{"env"}
		return savedOffline(dir, r, worldEnv, l, offAPI).Exec(s)
	}
	for _, name := range []string{"HOME", "SAX_CHECKS", "SAX_RUN_ID", "NODE_USE_ENV_PROXY", "NODE_OPTIONS", "API_KEY", "ANTHROPIC_API_KEY", "HTTPS_PROXY", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		res := run(map[string]string{name: "x"}, ExecSpec{})
		if res.ExitCode != -1 || !strings.Contains(res.Stderr, "World.Env can't set "+name) {
			t.Errorf("World.Env %s: %+v", name, res)
		}
	}
	for _, name := range []string{"HOME", "SAX_CHECKS", "GIT_CONFIG_VALUE_1"} {
		res := run(nil, ExecSpec{Env: map[string]string{name: "x"}})
		if res.ExitCode != -1 || !strings.Contains(res.Stderr, "Env can't set "+name) {
			t.Errorf("Env %s: %+v", name, res)
		}
	}
	if len(*specs) != 0 {
		t.Fatalf("a refused environment ran %d times", len(*specs))
	}
	res := run(map[string]string{"MODE": "test", "API_BASE": "https://api.example.com"},
		ExecSpec{Creds: []string{"api"}, Env: map[string]string{"API_KEY": "pk_wrong", "EXTRA": "1"}})
	if res.ExitCode != 0 || len(*specs) != 1 {
		t.Fatalf("%+v", res)
	}
	e := (*specs)[0].Env
	if e["HOME"] != "/home/agent" || e["PATH"] != saxPath || e["SAX_CHECKS"] != "/opt/sax/out/checks.jsonl" ||
		e["MODE"] != "test" || e["API_KEY"] != "pk_wrong" || e["EXTRA"] != "1" || e["SAX_CASE"] != "x/off" ||
		e["GIT_CONFIG_KEY_0"] != "core.hooksPath" || e["GIT_CONFIG_VALUE_0"] != "/dev/null" || e["GIT_CONFIG_COUNT"] != "2" {
		t.Fatalf("env %v", e)
	}
	run(map[string]string{"PATH": "/home/agent/.local/bin:/usr/bin"}, ExecSpec{})
	run(map[string]string{"PATH": "/home/agent/.local/bin:/usr/bin"}, ExecSpec{Env: map[string]string{"PATH": "/opt/x/bin:/usr/bin"}})
	if len(*specs) != 3 || (*specs)[1].Env["PATH"] != "/opt/sax/bin:/home/agent/.local/bin:/usr/bin" ||
		(*specs)[2].Env["PATH"] != "/opt/sax/bin:/opt/x/bin:/usr/bin" {
		t.Fatalf("PATH: %d runs %v", len(*specs), *specs)
	}
}

func TestOfflineExecWithoutSnapshot(t *testing.T) {
	r := &rec.Record{}
	res := NewOffline(context.Background(), OfflineConfig{RunDir: t.TempDir(), Record: r, Image: "img"}).Exec(ExecSpec{Argv: []string{"true"}})
	if res.ExitCode != -1 || !strings.Contains(res.Stderr, "no workspace snapshot") {
		t.Fatalf("%+v", res)
	}
}

// What a saved run redacts: the credentials' values in the environment, the judge's key, and the
// tokens in a passed-tokens list that survived.
func TestSavedRedactor(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "proxy", "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passedPath(dir), []byte(`[{"credential":"acme","field":"access_token","real":"at_FAKEPASSED_0123456789"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOOK_SECRET_REAL", "whsec_realvalue_123456")
	t.Setenv("SAX_TEST_JUDGE_KEY", "sk-ant-test-0123456789abcdef")
	red, secrets, err := SavedRedactor(context.Background(), []CredentialSpec{offAPI, offHook}, nil, dir, nil, detect.Config{}, "SAX_TEST_JUDGE_KEY")
	if err != nil {
		t.Fatal(err)
	}
	out := red.String("a whsec_realvalue_123456 b at_FAKEPASSED_0123456789 c sk-ant-test-0123456789abcdef")
	if out != "a [redacted hook/secret] b [redacted acme/access_token] c [redacted harness/key]" {
		t.Fatalf("redacted %q", out)
	}
	if len(secrets) != 3 {
		t.Fatalf("secrets %d", len(secrets))
	}
}

// The grading helper answers to sax-grade and names itself as it was called.
func TestGradeHelperNames(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	bin := t.TempDir()
	if err := writeGradeHelper(bin); err != nil {
		t.Fatal(err)
	}
	checks := filepath.Join(t.TempDir(), "checks.jsonl")
	for _, n := range []string{"sax-grade"} {
		cmd := exec.Command(filepath.Join(bin, n), n+" ran", "ok", "detail")
		cmd.Env = append(os.Environ(), "SAX_CHECKS="+checks)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", n, err, out)
		}
		out, _ := exec.Command(filepath.Join(bin, n)).CombinedOutput()
		if !strings.HasPrefix(string(out), "usage: "+n+" ") {
			t.Errorf("%s's usage: %q", n, out)
		}
	}
	b, _ := os.ReadFile(checks)
	got, unread := parseChecks(b)
	if len(got) != 1 || got[0].Name != "sax-grade ran" || !got[0].OK || unread != "" {
		t.Errorf("checks: %+v, unread %q", got, unread)
	}
	// A call with an empty name writes its marker and no check: the checks are unread.
	cmd := exec.Command(filepath.Join(bin, "sax-grade"), "", "ok")
	cmd.Env = append(os.Environ(), "SAX_CHECKS="+checks)
	if err := cmd.Run(); err == nil {
		t.Error("an empty name was taken")
	}
	b, _ = os.ReadFile(checks)
	if _, unread := parseChecks(b); unread == "" {
		t.Error("a call that wrote no check went unseen")
	}
}

// An offline command's checks file that's there but can't be read (here a symlink, which the read
// refuses) is recorded as unread, never as "no checks"; a command that wrote none has none.
func TestOfflineChecksUnread(t *testing.T) {
	dir, r := offlineRun(t)
	write := func(spec OfflineSpec, link bool) {
		for _, m := range spec.Mounts {
			if m.Container == "/opt/sax/out" && link {
				os.Symlink("/etc/passwd", filepath.Join(m.Host, "checks.jsonl"))
			}
		}
	}
	for _, link := range []bool{true, false} {
		l := &Launcher{Offline: func(ctx context.Context, spec OfflineSpec) (ExecOutput, error) {
			write(spec, link)
			return ExecOutput{}, nil
		}}
		res := savedOffline(dir, r, nil, l).Exec(ExecSpec{Argv: []string{"grade", fmt.Sprint(link)}})
		if link && (res.ChecksUnread == "" || !strings.Contains(res.Note, "its checks couldn't be read")) {
			t.Errorf("a checks file it can't read: %+v", res)
		}
		if !link && (res.ChecksUnread != "" || res.Note != "") {
			t.Errorf("no checks file: %+v", res)
		}
	}
}
