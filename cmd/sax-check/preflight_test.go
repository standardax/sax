package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
)

// probeSaw is a probe report whose unauthenticated read of the API answered status.
func probeSaw(status int, header map[string]string) *probe.Report {
	return &probe.Report{Exchanges: []probe.Exchange{{Check: checkcatalog.AuthErrorClarity, Method: "GET",
		URL: "https://api.acme.example/v2/files", UserAgent: "probe-ua", Status: status, Header: header}}}
}

func TestDefaultPreflight(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		prep *probe.Report
		want string // "" for a check
	}{
		{"keyless 401", probeSaw(401, nil), ""},
		{"keyless 402", probeSaw(402, nil), ""},
		{"keyless 200", probeSaw(200, nil), "answered 200 without a key"},
		{"no answer", probeSaw(0, nil), "got no answer"},
		{"no probe", nil, "got no answer"},
		{"bot wall", probeSaw(403, map[string]string{"cf-mitigated": "challenge"}), "a bot wall"},
	} {
		check, why := c.defaultPreflight(tc.prep)
		switch {
		case tc.want == "" && (why != "" || !check.Default || check.URL != "https://api.acme.example/v2/files" || check.Method != "GET"):
			t.Errorf("%s: %+v, %q", tc.name, check, why)
		case tc.want != "" && !strings.Contains(why, tc.want):
			t.Errorf("%s: why %q, want %q", tc.name, why, tc.want)
		}
	}
	off := *c
	api := *c.API
	api.Probe = "https://status.acme.example/ping"
	off.API = &api
	if _, why := off.defaultPreflight(probeSaw(401, nil)); !strings.Contains(why, "isn't one of the key's hosts") {
		t.Errorf("off scope: %q", why)
	}
}

func TestPreflightKeyPlacement(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	k, why := c.preflightKey()
	if why != "" || k.Header != "Authorization" || k.HeaderValue != "Bearer {{.key}}" || k.Hosts[0] != "api.acme.example" {
		t.Errorf("bearer: %+v %q", k, why)
	}
	q := *c
	cr := *c.Credential
	cr.Placement = []string{"query:api_key"}
	q.Credential = &cr
	if k, why := q.preflightKey(); why != "" || k.Header != "" || k.Query != "api_key" {
		t.Errorf("query: %+v %q", k, why)
	}
	cr.Placement = []string{"body:api_key"}
	if _, why := q.preflightKey(); !strings.Contains(why, "request body") {
		t.Errorf("body: %q", why)
	}
}

// stubPreflight replaces the preflight with one that returns out, and the key's resolution with
// a fixed value; it records the spec it got.
func stubPreflight(t *testing.T, out runfiles.Preflight) *preflight.Spec {
	t.Helper()
	got := &preflight.Spec{}
	oldRun, oldResolve := preflightRun, resolveSecret
	preflightRun = func(_ context.Context, s preflight.Spec) runfiles.Preflight { *got = s; return out }
	resolveSecret = func(context.Context, string) (string, error) { return "acme_sk_9f8e7d6c5b4a39281706f5e4d3c2b1a0", nil }
	t.Cleanup(func() { preflightRun, resolveSecret = oldRun, oldResolve })
	return got
}

func TestRunPreflightBlocksOnSetupFailure(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	failed := runfiles.Preflight{SchemaVersion: 4, Result: runfiles.PreflightSetupFailure, Message: "the test account's key was refused on api.acme.example (401)",
		Checks: []runfiles.PreflightCheck{{Name: "default", Credential: "key", Method: "GET", URL: "https://api.acme.example/v2/files", Status: 401, Result: runfiles.PreflightSetupFailure}}}
	spec := stubPreflight(t, failed)
	dir := t.TempDir()
	b := newBuilder(c, modeKeyed)
	if !runPreflight(context.Background(), c, options{runDir: dir}, probeSaw(401, nil), []string{modeKeyed}, b, io.Discard) {
		t.Fatal("a setup failure didn't block the run")
	}
	if spec.UserAgent != "probe-ua" || spec.Key.Real == "" || spec.Key.Placeholder == spec.Key.Real || spec.Dir != filepath.Join(dir, preflightDir) {
		t.Errorf("spec: ua %q, dir %q", spec.UserAgent, spec.Dir)
	}
	if !b.failed || b.rep.Preflight == nil || !strings.HasPrefix(b.skipped, "setup failure: the test account's key was refused") {
		t.Fatalf("failed %v, skipped %q", b.failed, b.skipped)
	}
	rep := b.finish()
	for _, r := range rep.Checks {
		if r.Check == checkcatalog.AccountPreflight && (r.Result != resFail || !strings.Contains(r.Detail, "setup failure")) {
			t.Errorf("account-preflight: %+v", r)
		}
		if r.Check == checkcatalog.AgentRuns && r.Result != resNotRun {
			t.Errorf("agent-runs: %+v", r)
		}
	}
	back, err := readPreflight(dir)
	if err != nil || back == nil || back.Result != runfiles.PreflightSetupFailure || back.Checks[0].Status != 401 {
		t.Fatalf("preflight.json: %+v, %v", back, err)
	}
	// -report gets the same block and the same "not run" reason from the run folder.
	r := newBuilder(c, modeKeyed)
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrevious(dir, r); err != nil {
		t.Fatal(err)
	}
	if r.rep.Preflight == nil || !r.failed || !strings.HasPrefix(r.skipped, "setup failure") {
		t.Errorf("-report: preflight %v, failed %v, skipped %q", r.rep.Preflight, r.failed, r.skipped)
	}
}

func TestRunPreflightOutcomes(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		result  string
		blocked bool
	}{
		{runfiles.PreflightPass, false},
		{runfiles.PreflightSkipped, false},
		{runfiles.PreflightInconclusive, true},
	} {
		stubPreflight(t, runfiles.Preflight{Result: tc.result, Message: "m"})
		b := newBuilder(c, modeKeyed)
		if got := runPreflight(context.Background(), c, options{runDir: t.TempDir()}, probeSaw(401, nil), []string{modeKeyed}, b, io.Discard); got != tc.blocked || b.failed != tc.blocked {
			t.Errorf("%s: blocked %v, failed %v", tc.result, got, b.failed)
		}
	}
	// No keyed step: nothing runs.
	stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightSetupFailure})
	b := newBuilder(c, modeKeyless)
	dir := t.TempDir()
	if runPreflight(context.Background(), c, options{runDir: dir}, nil, []string{modeKeyless}, b, io.Discard) || b.rep.Preflight != nil {
		t.Error("a keyless run ran the preflight")
	}
	if _, err := os.Stat(filepath.Join(dir, runfiles.PreflightFile)); err == nil {
		t.Error("a keyless run wrote preflight.json")
	}
}

// Without a check that can tell, the key isn't even read, and the runs go ahead.
func TestPreflightSkippedReadsNoKey(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightPass})
	resolveSecret = func(context.Context, string) (string, error) { t.Error("the key was read"); return "", nil }
	b := newBuilder(c, modeKeyed)
	if runPreflight(context.Background(), c, options{runDir: t.TempDir()}, probeSaw(200, nil), []string{modeKeyed}, b, io.Discard) {
		t.Fatal("blocked")
	}
	if b.rep.Preflight.Result != runfiles.PreflightSkipped || !strings.Contains(b.rep.Preflight.Message, "declare credential.preflight") {
		t.Errorf("got %+v", b.rep.Preflight)
	}
}

// A report.json without a preflight is never blocked by an earlier invocation's preflight.json.
func TestStalePreflightIsNotRead(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writePreflight(dir, runfiles.Preflight{Result: runfiles.PreflightSetupFailure, Message: "old"}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "report.json"), newBuilder(c, modeKeyless).finish()); err != nil {
		t.Fatal(err)
	}
	b := newBuilder(c, modeKeyless)
	if _, err := readPrevious(dir, b); err != nil {
		t.Fatal(err)
	}
	if b.rep.Preflight != nil || b.failed {
		t.Errorf("the stale preflight.json was read: %+v", b.rep.Preflight)
	}
	clearPreflight(dir)
	if _, err := os.Stat(filepath.Join(dir, runfiles.PreflightFile)); err == nil {
		t.Error("clearPreflight left it")
	}
}
