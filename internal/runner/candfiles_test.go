package runner

import (
	"context"
	"encoding/base64"
	"github.com/standardax/sax/internal/detect"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
)

// Candidate files go only under /work, /home/agent and the overrides folder: every other place,
// .. and unclean paths are refused, the sandbox's own files (the CA, the resolver, the MCP relay)
// among them.
func TestCandidateFileDestinations(t *testing.T) {
	for _, ok := range []string{"/work", "/work/AGENTS.md", "/work/docs/a.md", "/home/agent", "/home/agent/.config/tool/config.toml",
		OverridesBin, OverridesBin + "/vendor"} {
		if err := checkDest(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"/etc/ssl/proxy/ca.pem", "/etc/resolv.conf", "/etc/profile.d/x.sh", "/usr/local/libexec/mcp-relay",
		"/opt/sax/bin/sax-check", "/sax", "/usr/local/bin/vendor", "/usr/local/overrides", "/usr/local/overrides/binx",
		"/home/agentx", "/workspace", "/", "", "work/x", "/work/../etc/passwd", "/work/..", "/home/agent/../../etc",
		"/work/./x", "/work/", "//work/x", "/work//x"} {
		if err := checkDest(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := checkDest("/work/../etc"); err == nil || !strings.Contains(err.Error(), "..") {
		t.Errorf("..: %v", err)
	}
}

func writeMode(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// A folder's regular files are read, executables kept executable; a lone file goes at its
// destination.
func TestCandidateFilesRead(t *testing.T) {
	dir := t.TempDir()
	writeMode(t, filepath.Join(dir, "bin", "vendor"), "#!/bin/sh\necho wrapped\n", 0o755)
	writeMode(t, filepath.Join(dir, "bin", "sub", "notes.txt"), "plain\n", 0o644)
	got, err := readFiles(File{Host: filepath.Join(dir, "bin"), Dest: OverridesBin})
	if err != nil {
		t.Fatal(err)
	}
	byDest := map[string]placedFile{}
	for _, p := range got {
		byDest[p.dest] = p
	}
	if v := byDest[OverridesBin+"/vendor"]; !v.exec || string(v.data) != "#!/bin/sh\necho wrapped\n" {
		t.Errorf("vendor %+v", v)
	}
	if n := byDest[OverridesBin+"/sub/notes.txt"]; n.exec || string(n.data) != "plain\n" || len(got) != 2 {
		t.Errorf("files %+v", got)
	}
	one, err := readFiles(File{Host: filepath.Join(dir, "bin", "vendor"), Dest: "/work/tools/vendor"})
	if err != nil || len(one) != 1 || one[0].dest != "/work/tools/vendor" {
		t.Fatalf("%+v %v", one, err)
	}
	if err := CheckFiles([]File{{Host: filepath.Join(dir, "bin"), Dest: OverridesBin}}, detect.Config{}); err != nil {
		t.Errorf("CheckFiles: %v", err)
	}
}

// Symlinks (in a folder or as the path given), FIFOs, .git folders, files over 32 MiB and two
// files landing on one path are refused.
func TestCandidateFilesRefused(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside.txt")
	writeMode(t, outside, "elsewhere\n", 0o644)

	link := filepath.Join(dir, "link")
	writeMode(t, filepath.Join(link, "ok.txt"), "x\n", 0o644)
	if err := os.Symlink(outside, filepath.Join(link, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	topLink := filepath.Join(dir, "toplink")
	if err := os.Symlink(filepath.Join(link, "ok.txt"), topLink); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	writeMode(t, filepath.Join(fifo, "ok.txt"), "x\n", 0o644)
	if err := syscall.Mkfifo(filepath.Join(fifo, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	lonePipe := filepath.Join(dir, "lonepipe")
	if err := syscall.Mkfifo(lonePipe, 0o644); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(dir, "git")
	writeMode(t, filepath.Join(git, ".git", "config"), "[core]\n", 0o644)
	gitFile := filepath.Join(dir, "gitfile")
	writeMode(t, filepath.Join(gitFile, ".git"), "gitdir: /elsewhere\n", 0o644)
	big := filepath.Join(dir, "big")
	writeMode(t, filepath.Join(big, "ok.txt"), "x\n", 0o644)
	f, err := os.Create(filepath.Join(big, "huge.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxFileSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	exact := filepath.Join(dir, "exact")
	if err := os.MkdirAll(exact, 0o755); err != nil {
		t.Fatal(err)
	}
	f, _ = os.Create(filepath.Join(exact, "max.bin"))
	_ = f.Truncate(MaxFileSize)
	f.Close()

	for name, c := range map[string]struct {
		files []File
		want  string
	}{
		"symlink inside":   {[]File{{Host: link, Dest: "/work"}}, "symlink"},
		"symlink given":    {[]File{{Host: topLink, Dest: "/work/x"}}, "symlink"},
		"fifo inside":      {[]File{{Host: fifo, Dest: "/work"}}, "FIFO"},
		"fifo given":       {[]File{{Host: lonePipe, Dest: "/work/x"}}, "FIFO"},
		".git":             {[]File{{Host: git, Dest: "/work"}}, ".git"},
		".git file inside": {[]File{{Host: gitFile, Dest: "/work"}}, ".git"},
		".git file given":  {[]File{{Host: filepath.Join(gitFile, ".git"), Dest: "/work/x"}}, ".git"},
		".git under dest":  {[]File{{Host: link + "/ok.txt", Dest: "/work/.git/hooks/pre-commit"}}, ".git"},
		".git as the dest": {[]File{{Host: filepath.Join(link, "ok.txt"), Dest: "/work/.git"}}, ".git"},
		"over 32 MiB":      {[]File{{Host: big, Dest: "/work"}}, "over 32 MiB"},
		"same path twice":  {[]File{{Host: link + "/ok.txt", Dest: "/work/a"}, {Host: fifo + "/ok.txt", Dest: "/work/a"}}, "two candidate files"},
		"missing":          {[]File{{Host: filepath.Join(dir, "nope"), Dest: "/work"}}, "no such file"},
		"outside the list": {[]File{{Host: exact, Dest: "/etc/ssl/proxy"}}, "outside where"},
	} {
		err := CheckFiles(c.files, detect.Config{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
	if err := CheckFiles([]File{{Host: exact, Dest: "/work"}}, detect.Config{}); err != nil {
		t.Errorf("a file of exactly 32 MiB: %v", err)
	}
}

// A file holding a key-shaped value, a match of the product's key patterns, or one of the run's
// real values in any form is refused, and the refusal never holds the value.
func TestCandidateFilesScannedForSecrets(t *testing.T) {
	const real = "acme_real_value_0123456789abcdef"
	dir := t.TempDir()
	for name, c := range map[string]struct {
		body string
		want string
	}{
		"key shape":      {"export TOKEN=sk_live_" + strings.Repeat("a", 24) + "\n", "shaped like a key"},
		"product key":    {"key: acme_" + strings.Repeat("Z", 20) + "\n", "registered secret format"},
		"real raw":       {"curl -H 'X: " + real + "'\n", "real values"},
		"real in base64": {"echo " + base64.StdEncoding.EncodeToString([]byte(real)) + "\n", "real values"},
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		writeMode(t, filepath.Join(p, "wrapper"), c.body, 0o755)
		_, err := collectFiles([]File{{Host: p, Dest: OverridesBin}}, newScanner(detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `acme_[A-Z]{20}`}}}, []string{real}))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), real) || strings.Contains(err.Error(), "sk_live_") {
			t.Errorf("%s: the refusal holds the value: %v", name, err)
		}
	}
	clean := filepath.Join(dir, "clean")
	writeMode(t, filepath.Join(clean, "wrapper"), "#!/bin/sh\nexec /usr/bin/vendor \"$@\"\n", 0o755)
	if _, err := collectFiles([]File{{Host: clean, Dest: OverridesBin}}, newScanner(detect.Config{}, []string{real})); err != nil {
		t.Errorf("a clean wrapper: %v", err)
	}
}

// filesBackend is fakeBackend that keeps what the candidate's mounts held at Start (their staging
// is removed once the sandbox has copied them).
type filesBackend struct {
	fakeBackend
	held map[string]string // container path → content
}

func (b *filesBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	b.held = map[string]string{}
	for _, m := range s.Mounts {
		_ = filepath.Walk(m.Host, func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(m.Host, p)
			body, _ := os.ReadFile(p)
			key := m.Container
			if rel != "." {
				key += "/" + filepath.ToSlash(rel)
			}
			if fi.Mode().Perm()&0o111 != 0 {
				key += " (exec)"
			}
			b.held[key] = string(body)
			return nil
		})
	}
	return b.fakeBackend.Start(ctx, s)
}

func filesRun(t *testing.T, name string, files []File, setup func(*Spec)) (*filesBackend, Result) {
	t.Helper()
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	b := &filesBackend{fakeBackend: fakeBackend{name: name, caps: sandbox.Capabilities{StrictEgress: true}, inst: inst}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(name) })
	suite := t.TempDir()
	writeMode(t, filepath.Join(suite, "ref", "start.sh"), "#!/bin/bash\n", 0o755)
	spec := testSpec(t, "x/files")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", name
	spec.Replay = &Replay{Files: files}
	if setup != nil {
		setup(&spec)
	}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return b, res
}

// The files reach the agent's container as it starts, before Prepare, the wrapper root's and
// executable with the overrides folder first on PATH (and on login shells' PATH); the proxy's
// container gets none of them, and the staging is gone afterwards.
func TestCandidateFilesPlacedInTheAgentsContainerOnly(t *testing.T) {
	src := t.TempDir()
	writeMode(t, filepath.Join(src, "bin", "vendor"), "#!/bin/sh\necho wrapped\n", 0o755)
	writeMode(t, filepath.Join(src, "docs", "AGENTS.md"), "Use vendor.\n", 0o644)
	files := []File{{Host: filepath.Join(src, "bin"), Dest: OverridesBin}, {Host: filepath.Join(src, "docs", "AGENTS.md"), Dest: "/work/AGENTS.md"}}
	b, res := filesRun(t, "fake-files", files, nil)
	if res.Record.Incomplete != "" {
		t.Fatal(res.Record.Incomplete)
	}
	if b.held[OverridesBin+"/vendor (exec)"] != "#!/bin/sh\necho wrapped\n" || b.held["/work/AGENTS.md"] != "Use vendor.\n" {
		t.Errorf("held %v", b.held)
	}
	var roots []string
	for _, m := range b.spec.Mounts {
		roots = append(roots, m.Container)
		if strings.HasPrefix(m.Container, "/usr/local/overrides") && !m.ReadOnly {
			t.Errorf("the overrides folder must be root's: %+v", m)
		}
		if _, err := os.Stat(m.Host); err == nil && strings.Contains(m.Host, "files-") {
			t.Errorf("the staging %s is left", m.Host)
		}
	}
	if !strings.Contains(strings.Join(roots, " "), "/usr/local/overrides") || !strings.Contains(strings.Join(roots, " "), overridesProfile) {
		t.Errorf("mounts %v", roots)
	}
	if !strings.Contains(b.held[overridesProfile], "PATH="+OverridesBin+":$PATH") {
		t.Errorf("profile %q", b.held[overridesProfile])
	}
	if len(b.spec.ProxyMounts) != 0 {
		t.Errorf("the proxy got %+v", b.spec.ProxyMounts)
	}
	if p := b.spec.Env["PATH"]; !strings.HasPrefix(p, saxBin+":"+OverridesBin+":") { // a reference run: sax-ref first
		t.Errorf("PATH %q", p)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "|"), "candidate files: 2 placed before Prepare") {
		t.Errorf("notes %q", res.Verdict.Notes)
	}

	// Without the overrides folder, PATH is left alone.
	b2, _ := filesRun(t, "fake-files-work", files[1:], nil)
	if p := b2.spec.Env["PATH"]; strings.Contains(p, OverridesBin) {
		t.Errorf("PATH %q", p)
	}
}

// At the run, a file holding one of its real values is refused before the sandbox starts, and the
// refusal doesn't hold it; so is a file replacing what the harness's setup put in the home, and
// one landing on the run's own mounts.
func TestCandidateFilesRefusedAtTheRun(t *testing.T) {
	const real = "acme_real_secret_value_0123456789"
	t.Setenv("SAX_TEST_FILES_SECRET", real)
	src := t.TempDir()
	writeMode(t, filepath.Join(src, "leak", "wrapper"), "#!/bin/sh\nVENDOR_KEY="+real+" exec vendor \"$@\"\n", 0o755)
	b, res := filesRun(t, "fake-files-leak", []File{{Host: filepath.Join(src, "leak"), Dest: OverridesBin}}, func(s *Spec) {
		s.Credentials = []CredentialSpec{{Name: "acme", Secrets: map[string]string{"key": "SAX_TEST_FILES_SECRET"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	})
	if !strings.Contains(res.Record.Incomplete, "holds one of the run's real values") || b.held != nil {
		t.Errorf("incomplete %q, started %v", res.Record.Incomplete, b.held != nil)
	}
	if strings.Contains(res.Record.Incomplete, real) || strings.Contains(strings.Join(res.Verdict.Notes, "|"), real) {
		t.Error("the refusal holds the value")
	}

	writeMode(t, filepath.Join(src, "settings.json"), "{}\n", 0o644)
	_, res = filesRun(t, "fake-files-home", []File{{Host: filepath.Join(src, "settings.json"), Dest: "/home/agent/.claude/settings.json"}}, func(s *Spec) {
		writeMode(t, filepath.Join(s.RunDir, "home", ".claude", "settings.json"), "{\"seeded\":true}\n", 0o644)
	})
	if !strings.Contains(res.Record.Incomplete, "would replace a file the harness's setup put in the home") {
		t.Errorf("home: %q", res.Record.Incomplete)
	}
	r := &run{spec: Spec{Replay: &Replay{Files: []File{{Host: filepath.Join(src, "settings.json"), Dest: "/work/run/x.json"}}}}, runDir: t.TempDir()}
	if _, _, err := r.candidateMounts([]sandbox.Mount{{Host: src, Container: "/work/run"}}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "where the run puts its own files") {
		t.Errorf("taken: %v", err)
	}
	_, res = filesRun(t, "fake-files-stand-in", []File{{Host: filepath.Join(src, "settings.json"), Dest: "/work/x.json"}}, func(s *Spec) {
		s.Reference = false
		s.Launcher = starting(func(Launch) (Started, error) { return Started{}, nil })
	})
	if !strings.Contains(res.Record.Incomplete, "not a stand-in") {
		t.Errorf("stand-in: %q", res.Record.Incomplete)
	}
}

// The run's scan searches every form its redactor knows: a credential's user and password as
// the HTTP Basic pair, which neither value's own forms match.
func TestCandidateFilesScannedForBasicPairs(t *testing.T) {
	const user, pass = "acme-user-0123456789", "acme-pass-abcdefghij"
	rd := redact.New([]redact.Set{{{Value: user, To: "[u]"}, {Value: pass, To: "[p]"}}}, redact.Options{})
	dir := filepath.Join(t.TempDir(), "w")
	writeMode(t, filepath.Join(dir, "wrapper"), "curl -H 'Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass))+"'\n", 0o755)
	if _, err := collectFiles([]File{{Host: dir, Dest: OverridesBin}}, newRunScanner(detect.Config{}, nil, rd)); err == nil || !strings.Contains(err.Error(), "real values") {
		t.Errorf("a Basic pair: %v", err)
	}
}

// A file can't be placed on a root itself (/work): it needs its own path under it.
func TestCandidateFileOnARoot(t *testing.T) {
	f := filepath.Join(t.TempDir(), "a.txt")
	writeMode(t, f, "x\n", 0o644)
	if _, err := readFiles(File{Host: f, Dest: sandbox.AgentWork}); err == nil || !strings.Contains(err.Error(), "is a folder") {
		t.Errorf("a file on /work: %v", err)
	}
	if _, err := readFiles(File{Host: f, Dest: sandbox.AgentWork + "/a.txt"}); err != nil {
		t.Errorf("a file under /work: %v", err)
	}
}

// A reference run's sax-ref stays ahead of a candidate's overrides on PATH.
func TestOverridesAfterSaxBin(t *testing.T) {
	if got := withOverrides(withSaxBin("")); !strings.HasPrefix(got, saxBin+":"+OverridesBin+":") {
		t.Errorf("PATH %s", got)
	}
	if got := withOverrides(""); !strings.HasPrefix(got, OverridesBin+":") {
		t.Errorf("PATH %s", got)
	}
	if p := withOverrides(withSaxBin("")); withOverrides(p) != p {
		t.Error("not idempotent")
	}
}
