package runner

import (
	"context"
	"github.com/standardax/sax/internal/detect"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneGitRepoAtPinnedCommit(t *testing.T) {
	src := t.TempDir()
	git(t, src, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(src, "app/README.md"), "first\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "one")
	first := git(t, src, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(src, "app/README.md"), "second\n")
	git(t, src, "commit", "-q", "-am", "two")
	bare := filepath.Join(t.TempDir(), "repo.git")
	git(t, src, "clone", "-q", "--bare", src, bare)

	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	g := GitRepo{URL: bare, Ref: first, Folder: "app"}
	if err := cloneGitRepo(context.Background(), g, work); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(work, "app/README.md"))
	if err != nil || string(b) != "first\n" {
		t.Fatalf("checked out %q, %v", b, err)
	}
	if got := git(t, work, "rev-parse", "HEAD"); got != first {
		t.Fatalf("HEAD %s", got)
	}
	if d := AgentDir(&g); d != "/work/app" {
		t.Fatalf("agent dir %q", d)
	}
	if d := AgentDir(nil); d != "/work" {
		t.Fatalf("agent dir %q", d)
	}

	for _, bad := range []GitRepo{
		{URL: bare, Ref: "main"},
		{URL: bare, Ref: first[:12]},
		{URL: bare, Ref: strings.ToUpper(first)},
		{URL: bare, Ref: first, Folder: "../escape"},
		{URL: "--upload-pack=touch /tmp/x", Ref: first},
		{URL: "ext::sh -c touch% /tmp/x", Ref: first},
	} {
		if err := cloneGitRepo(context.Background(), bad, filepath.Join(t.TempDir(), "w")); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if err := cloneGitRepo(context.Background(), GitRepo{URL: bare, Ref: first, Folder: "missing"}, filepath.Join(t.TempDir(), "w")); err == nil {
		t.Error("a missing folder was accepted")
	}
}

func TestInstallSkills(t *testing.T) {
	suite := t.TempDir()
	writeFile(t, filepath.Join(suite, "skills/acme/SKILL.md"), "---\nname: acme\ndescription: Acme\n---\nUse the sandbox.\n")
	writeFile(t, filepath.Join(suite, "skills/acme/ref/api.md"), "reference\n")

	mux := http.NewServeMux()
	mux.HandleFunc("/docs/alt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><title>Alt page</title><link rel="alternate" type="text/markdown" href="/raw/alt.md"></head><body>HTML body</body></html>`))
	})
	mux.HandleFunc("/raw/alt.md", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Write([]byte("---\ntitle: x\n---\n# Alt\n\nMarkdown from the alternate.\n"))
	})
	mux.HandleFunc("/docs/md", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><title>MD page</title></head><body>HTML</body></html>`))
	})
	mux.HandleFunc("/docs/md.md", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("# MD\n\nThe .md variant.\n"))
	})
	mux.HandleFunc("/docs/html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><title>Plain &amp; simple</title><script>var x=1;</script></head><body><nav>menu</nav><h1>Install</h1><p>Run <code>npm i x</code>.</p></body></html>`))
	})
	mux.HandleFunc("/docs/key", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		w.Write([]byte("# Key\n\nexport KEY=sk_live_abcdefghijklmnop\n"))
	})
	mux.HandleFunc("/docs/acme", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		w.Write([]byte("# Acme\n\nkey acme_0123456789ab\n"))
	})
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/docs/html", http.StatusFound) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	home := t.TempDir()
	skills := []Skill{
		{Name: "acme", Dir: "skills/acme"},
		{Name: "alt", Page: srv.URL + "/docs/alt"},
		{Name: "md", Page: srv.URL + "/docs/md"},
		{Name: "html", Page: srv.URL + "/old"},
	}
	if err := installSkills(context.Background(), skills, suite, home, srv.Client(), detect.Config{}); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(home, ".claude/skills", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("acme/SKILL.md") != "---\nname: acme\ndescription: Acme\n---\nUse the sandbox.\n" || read("acme/ref/api.md") != "reference\n" {
		t.Fatal("the Dir skill wasn't copied whole")
	}
	alt := read("alt/SKILL.md")
	if !strings.HasPrefix(alt, "---\nname: \"alt\"\ndescription: \"Alt page ("+srv.URL+"/docs/alt)\"\n---\n\n# Alt\n\nMarkdown from the alternate.") || strings.Contains(alt, "HTML body") || strings.Contains(alt, "title: x") {
		t.Fatalf("alt:\n%s", alt)
	}
	if md := read("md/SKILL.md"); !strings.Contains(md, "The .md variant.") || !strings.Contains(md, `description: "MD page`) {
		t.Fatalf("md:\n%s", md)
	}
	h := read("html/SKILL.md")
	if !strings.Contains(h, "Install\n\nRun npm i x.") || strings.Contains(h, "var x") || strings.Contains(h, "menu") || !strings.Contains(h, `description: "Plain & simple`) {
		t.Fatalf("html:\n%s", h)
	}

	// A Dir without SKILL.md, and a page that fails, are errors.
	writeFile(t, filepath.Join(suite, "skills/empty/README.md"), "x")
	if err := installSkills(context.Background(), []Skill{{Name: "empty", Dir: "skills/empty"}}, suite, t.TempDir(), nil, detect.Config{}); err == nil {
		t.Error("a Dir without SKILL.md was installed")
	}
	if err := installSkills(context.Background(), []Skill{{Name: "gone", Page: srv.URL + "/nope"}}, suite, t.TempDir(), srv.Client(), detect.Config{}); err == nil {
		t.Error("a 404 page was installed")
	}
	// A page holding a key-shaped value, or one matching the product's key patterns, is refused.
	for _, c := range []struct{ path, pat string }{{"/docs/key", ""}, {"/docs/acme", `acme_[a-z0-9]{12}`}} {
		var pats detect.Config
		if c.pat != "" {
			pats = detect.Config{Formats: []detect.Format{{Name: "acme", Pattern: c.pat}}}
		}
		home := t.TempDir()
		err := installSkills(context.Background(), []Skill{{Name: "k", Page: srv.URL + c.path}}, suite, home, srv.Client(), pats)
		if err == nil || !strings.Contains(err.Error(), "shaped like a key") {
			t.Errorf("%s: %v", c.path, err)
		}
		if _, err := os.Stat(filepath.Join(home, ".claude/skills/k/SKILL.md")); err == nil {
			t.Errorf("%s: written", c.path)
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A Page skill is fetched only from public addresses (a page on this machine, or a redirect to
// one, is refused), and a markdown alternate on another origin is ignored; one on the page's own
// origin is read.
func TestPageSkillAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "# hi\n") }))
	defer srv.Close()
	if _, err := pageSkill(context.Background(), Skill{Name: "x", Page: srv.URL + "/doc.md"}, nil); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("a loopback page: %v", err)
	}
	for base, want := range map[string]string{
		"https://docs.example.com/a": "https://docs.example.com/a.md",
	} {
		body := `<link rel="alternate" type="text/markdown" href="/a.md"><link rel="alternate" type="text/markdown" href="https://evil.example/x.md">`
		if got := markdownAlternate(body, base); got != want {
			t.Errorf("same origin: %q", got)
		}
		if got := markdownAlternate(`<link rel="alternate" type="text/markdown" href="http://169.254.169.254/latest">`, base); got != "" {
			t.Errorf("another origin: %q", got)
		}
	}
}

// Each dropped element ends at its own closing tag: a closing tag of another kind inside it (a
// "</style>" in a script's string) doesn't end it early, nor does it swallow the text after.
func TestHTMLTextDropsWholeElements(t *testing.T) {
	page := `<nav>menu</nav><p>Intro</p><script>var s = "</style>"; secret()</script><p>Body</p><style>p{}</style><footer>f</footer>`
	got := htmlText(page)
	if got != "Intro\n\nBody" && got != "Intro\nBody" {
		t.Errorf("%q", got)
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "menu") {
		t.Errorf("hidden text kept: %q", got)
	}
}

// A page over the limit is refused, not installed cut short as if whole.
func TestPageSkillTooBig(t *testing.T) {
	big := strings.Repeat("x", skillPageMax+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, big) }))
	defer srv.Close()
	if _, err := pageSkill(context.Background(), Skill{Name: "big", Page: srv.URL + "/doc.md"}, srv.Client()); err == nil || !strings.Contains(err.Error(), "over 2 MiB") {
		t.Errorf("%v", err)
	}
}
