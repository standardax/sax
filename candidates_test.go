package sax

import (
	"context"
	"encoding/json"
	"github.com/standardax/sax/internal/detect"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// staticResolver answers every name with addrs.
func staticResolver(addrs ...string) func(context.Context, string) ([]net.IPAddr, error) {
	return func(context.Context, string) ([]net.IPAddr, error) {
		var out []net.IPAddr
		for _, a := range addrs {
			out = append(out, net.IPAddr{IP: net.ParseIP(a)})
		}
		return out, nil
	}
}

// -pages-url takes public previews only: every loopback, private and link-local form, by address
// or by a name that is one or resolves to one, is refused before anything runs, with what to do
// instead (exit 2); a public preview is taken.
func TestPagesURLRefusesLocalPreviews(t *testing.T) {
	public := staticResolver("93.184.215.14")
	for _, preview := range []string{
		"http://localhost:3000", "http://LOCALHOST:3000/docs", "http://127.0.0.1:3000", "http://127.8.9.10", "http://[::1]:3000",
		"http://docs.localhost:8080", "http://host.docker.internal:3000", "http://10.0.0.5", "http://172.16.4.2", "http://192.168.1.20:4000",
		"http://169.254.169.254", "http://[fe80::1]", "http://0.0.0.0:3000", "http://devbox", "http://docs.internal", "http://printer.local",
		// The shared filter's special-use ranges (internal/netguard): carrier-grade NAT, benchmarking,
		// NAT64 and 6to4 forms of a private address.
		"http://100.64.0.1", "http://198.18.0.1", "http://[64:ff9b::a00:1]", "http://[2002:a00:1::1]",
	} {
		_, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=" + preview}, public)
		if err == nil {
			t.Errorf("%s was taken", preview)
			continue
		}
		msg := err.Error()
		for _, want := range []string{"-pages-url: " + strings.TrimSuffix(strings.TrimSuffix(preview, "/docs"), "") + " is on ", ", and runs can't reach it (the sandbox's proxy only reaches public addresses)",
			"Build the docs to static files and pass the folder instead: -pages https://docs.vendor.com=./out", "Or deploy a public preview and pass its URL"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: the refusal lacks %q: %s", preview, want, msg)
			}
		}
		if exitCode(err) != 2 {
			t.Errorf("%s: exit %d", preview, exitCode(err))
		}
	}
	if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=http://localhost:3000"}, public); err == nil ||
		!strings.HasPrefix(err.Error(), "-pages-url: http://localhost:3000 is on this machine, and runs can't reach it") {
		t.Errorf("localhost: %v", err)
	}
	if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=http://10.0.0.5"}, public); err == nil ||
		!strings.HasPrefix(err.Error(), "-pages-url: http://10.0.0.5 is on a private network, and runs can't reach it") {
		t.Errorf("RFC 1918: %v", err)
	}
	// A name resolving to a private address (a preview tunnel or a hosts entry pointing home).
	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "::1", "fd00::5", "100.64.0.9", "64:ff9b::7f00:1"} {
		if _, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com=https://pr-1.preview.example"}, staticResolver("93.184.215.14", addr)); err == nil || !strings.Contains(err.Error(), "runs can't reach it") {
			t.Errorf("a name resolving to %s: %v", addr, err)
		}
	}
	got, err := pagesURLs(context.Background(), []string{"https://docs.vendor.com/guide/=https://pr-12.preview.vendor.app/guide/"}, public)
	if err != nil || len(got) != 1 || got[0].Origin != "https://docs.vendor.com/guide/" || got[0].Preview != "https://pr-12.preview.vendor.app/guide/" {
		t.Errorf("a public preview: %+v %v", got, err)
	}
	if _, err := pagesURLs(context.Background(), []string{"https://93.184.215.14/"}, public); err == nil {
		t.Error("a spec without = was taken")
	}
	for _, bad := range []string{"docs.vendor.com=https://p.example", "https://docs.vendor.com=ftp://p.example", "https://docs.vendor.com?x=1=https://p.example"} {
		if _, err := pagesURLs(context.Background(), []string{bad}, public); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// fix refuses a local -pages-url before its first run, through the shared candidate flags.
func TestFixRefusesLocalPagesURL(t *testing.T) {
	s, suiteDir := fixSuite(t)
	runs := 0
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		runs++
		return verdict.Run{}, &rec.Record{}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "fix"), SuiteDir: suiteDir}, N: 2,
		Cand: candidateArgs{PagesURL: stringList{"https://docs.vendor.test=http://localhost:3000"}}}
	if _, err := runFix(context.Background(), os.Stderr, s.lower(), a, fake); err == nil || !strings.Contains(err.Error(), "-pages https://docs.vendor.test=./out") || exitCode(err) != 2 {
		t.Errorf("refusal %v", err)
	}
	if runs != 0 {
		t.Errorf("%d runs made", runs)
	}
}

// run takes fix's candidate inputs for one trial run: the proxy gets the candidate with no
// cassette, the record lists every input with its content's hash, and a selection is refused.
func TestRunWithCandidates(t *testing.T) {
	b := &replayBackend{name: "fake-run-candidates", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	pages := t.TempDir()
	if err := os.WriteFile(filepath.Join(pages, "quote.md"), []byte("# GROUND_HD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shimFile := filepath.Join(t.TempDir(), "shim.json")
	sb, _ := json.Marshal([]map[string]any{{"name": "g", "match": map[string]any{"method": "POST", "pattern": map[string]any{"host": "api.vendor.test", "path": "/v1/calc"}, "status": 400},
		"respond": map[string]any{"body_json": []string{"valid: GROUND_HD"}}}})
	if err := os.WriteFile(shimFile, sb, 0o644); err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrapper, "vendor"), []byte("#!/bin/sh\nexec /usr/bin/vendor --hint \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "run"), SuiteDir: suiteDir, Reference: true, Sandbox: b.name}
	a := candidateArgs{Pages: stringList{"https://docs.vendor.test/=" + pages}, Shims: stringList{shimFile}, Files: stringList{wrapper + "=" + runner.OverridesBin},
		PagesURL: stringList{"https://docs.vendor.test/blog/=https://pr-3.preview.vendor.app/blog/"}, Resolve: staticResolver("93.184.215.14")}
	o, err := withCandidates(context.Background(), s.lower(), o, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.Replay == nil || o.Replay.Cassette != "" || len(o.Replay.Pages) != 1 || len(o.Replay.Shims) != 1 || len(o.Replay.PageURLs) != 1 || len(o.Replay.Files) != 1 {
		t.Fatalf("replay %+v", o.Replay)
	}
	_, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]rec.Candidate{}
	for _, c := range r.Candidates {
		flags[c.Flag] = c
	}
	if c := flags["-pages"]; !strings.HasSuffix(c.Value, "="+pages) || len(c.SHA256) != 64 {
		t.Errorf("-pages %+v", c)
	}
	if c := flags["-shim"]; c.Value != shimFile || len(c.SHA256) != 64 {
		t.Errorf("-shim %+v", c)
	}
	if c := flags["-pages-url"]; c.Value != "https://docs.vendor.test/blog/=https://pr-3.preview.vendor.app/blog/" || c.SHA256 != "" {
		t.Errorf("-pages-url %+v", c)
	}
	if c := flags["-files"]; c.Value != wrapper+"="+runner.OverridesBin || len(c.SHA256) != 64 {
		t.Errorf("-files %+v", c)
	}
	// The files go to the agent's container; the proxy's mounts are the pages' alone.
	placed := false
	for _, m := range b.spec.Mounts {
		placed = placed || m.Container == "/usr/local/overrides"
	}
	for _, m := range b.spec.ProxyMounts {
		if !strings.Contains(m.Container, "/pages") {
			t.Errorf("the proxy got %+v", m)
		}
	}
	if !placed || !strings.HasPrefix(b.spec.Env["PATH"], "/opt/sax/bin:"+runner.OverridesBin+":") { // a reference run: sax-ref first
		t.Errorf("mounts %+v PATH %q", b.spec.Mounts, b.spec.Env["PATH"])
	}
	saved, _ := os.ReadFile(filepath.Join(o.RunDir, "record.json"))
	if !strings.Contains(string(saved), `"candidates"`) {
		t.Error("record.json lost the candidates")
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b.spec.ProxyConfig, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Replay == nil || cfg.Replay.Cassette != "" || len(cfg.Replay.Pages) != 1 || len(cfg.Replay.PageURLs) != 1 || len(cfg.Replay.Shims) != 1 {
		t.Errorf("proxy config %+v", cfg.Replay)
	}
	// Without candidates nothing changes: no replay, no list.
	plain, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{}, nil)
	if err != nil || plain.Replay != nil || plain.Candidates != nil {
		t.Errorf("no candidates: %+v %v", plain.Replay, err)
	}
	// Candidates are tried on one case.
	if _, err := withCandidates(context.Background(), s.lower(), runOptions{}, a, nil); err == nil || !strings.Contains(err.Error(), "give -case") {
		t.Errorf("a selection with candidates: %v", err)
	}
	// A skill is Claude Code's alone, on every harness the run names.
	skill := filepath.Join(t.TempDir(), "my-skill")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: my-skill\n---\n"), 0o644)
	if _, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{Skills: stringList{skill}}, []string{"claude-code", "codex"}); err == nil {
		t.Error("a skill on codex was taken")
	}
}

// -files is refused before anything runs (exit 2) for a destination outside /work, /home/agent
// and the overrides folder, for .., and for a key-shaped value in a file.
func TestRunRefusesBadCandidateFiles(t *testing.T) {
	s, _ := fixSuite(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "w"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	leak := t.TempDir()
	if err := os.WriteFile(filepath.Join(leak, "w"), []byte("KEY=ghp_"+strings.Repeat("a", 30)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string]string{
		dir + "=/etc/ssl/proxy":                  "outside where candidate files go",
		dir + "=/usr/local/libexec":              "outside where candidate files go",
		dir + "=/work/../etc":                    "has .. in it",
		dir + "/w=work/w":                        "clean absolute path",
		dir:                                      "wants <host-path>=<dest>",
		leak + "=" + runner.OverridesBin:         "shaped like a key",
		filepath.Join(dir, "missing") + "=/work": "no such file",
	} {
		_, err := withCandidates(context.Background(), s.lower(), runOptions{Case: "use/calc"}, candidateArgs{Files: stringList{spec}}, nil)
		if err == nil || !strings.Contains(err.Error(), want) || exitCode(err) != 2 {
			t.Errorf("%s: %v", spec, err)
		}
	}
}

// A fix's candidate arm records its candidates; the other arms record none.
func TestFixCandidateArmRecordsCandidates(t *testing.T) {
	s, _ := fixSuite(t)
	var seen = map[string][]rec.Candidate{}
	run := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		seen[filepath.Base(filepath.Dir(o.RunDir))] = o.Candidates
		return verdict.Run{}, &rec.Record{}, nil
	}
	cands := []rec.Candidate{{Flag: "-shim", Value: "/x.json", SHA256: "ab"}}
	rf := fixRuns(s.lower(), runOptions{Case: "use/calc"}, map[string]*runner.Replay{"baseline": {}, "candidate": {}}, cands, run)
	dir := t.TempDir()
	for _, arm := range []string{"baseline", "candidate"} {
		if _, err := rf(context.Background(), measure.RunReq{Case: "use/calc", RunDir: filepath.Join(dir, arm, "0"), Arm: arm}); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen["candidate"]) != 1 || len(seen["baseline"]) != 0 {
		t.Errorf("candidates by arm %+v", seen)
	}
}

// -files are checked against the product's secret formats before anything runs.
func TestCandidateFilesUseKeyPatterns(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(p, []byte("token acme_live_ABCDEFGHIJKLMNOP\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := candidateFiles([]string{p + "=/work/notes.txt"}, detect.Config{}); err != nil {
		t.Fatalf("without patterns: %v", err)
	}
	if _, err := candidateFiles([]string{p + "=/work/notes.txt"}, detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `acme_live_[A-Z]{16}`}}}); err == nil {
		t.Error("a file holding a secret format's match was accepted")
	}
}
