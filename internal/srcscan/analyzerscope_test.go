package srcscan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadSrc loads a one-file suite package from src.
func loadSrc(t *testing.T, src string) *Pkg {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "suite.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const analyzerScopeSuite = `package main

import (
	"database/sql"
	"net"
	"net/http"
	"os"

	"github.com/standardax/sax"
	"golang.org/x/sync/errgroup"
)

var token string
var replied bool

func init() { token = os.Getenv("TOKEN") }

type counter struct{ n int }

func (c *counter) bump() { c.n++ }

var byName = map[string]sax.Case{
	"a": {ID: "s3/a",
		Drive: func(s *sax.Session) { replied = true },
		Check: func(t *sax.T, r *sax.Record) {
			var ns sql.NullString
			var addr net.Addr
			req := &http.Request{}
			_, _, _ = ns, addr, req
			_ = http.NoBody
			if replied || token != "" {
				return
			}
			if r.Holds(sax.Judge("the agent was polite")) {
				t.Require(r.Commands().Exists())
			}
		}},
}

var ptrs = []*sax.Case{{ID: "s3/b", Check: func(t *sax.T, r *sax.Record) {
	if r.Replies().Len() == 0 {
		return
	}
	t.Require(r.Commands().Exists())
	var g errgroup.Group
	g.TryGo(func() error { return nil })
	c := counter{}
	c.bump()
	if c.n > 0 {
		t.Require(r.Edits().Exists())
	}
}}}
`

// The analyzer's scope: what it follows and what it leaves to the case hash.
func TestAnalyzerScope(t *testing.T) {
	p := loadSrc(t, analyzerScopeSuite)
	ids, all := p.LiteralIDs()
	if !ids["s3/a"] || !ids["s3/b"] || !all {
		t.Fatalf("cases in a map and a []*sax.Case: %v %v", ids, all)
	}
	if !p.HoldsJudge(p.CaseByID("s3/a")) || p.HoldsJudge(p.CaseByID("s3/b")) {
		t.Errorf("HoldsJudge")
	}
	a := p.Analyze()
	text := strings.Join(a.Findings, "\n") + "\n--\n" + strings.Join(a.Warnings, "\n")
	for _, want := range []string{
		"reads the environment (os.Getenv), reached from Check of s3/a (through init, which sets token)",
		"reads the package variable replied, which a function literal assigns",
		"starts a goroutine (g.TryGo)",
		"after the early return at",
		"inside the if at", // c.n after c.bump() isn't fixed
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	for _, not := range []string{"(sql.NullString)", "(net.Addr)", "(http.Request)", "(http.NoBody)"} {
		if strings.Contains(text, not) {
			t.Errorf("a type or value that reaches nothing is reported, %s:\n%s", not, text)
		}
	}
}

// An absolute directory is hashed where it is, not joined to the suite's.
func TestHashDirAbsolute(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var a, b strings.Builder
	if err := HashDir(&a, "/somewhere/else", dir); err != nil {
		t.Fatal(err)
	}
	if err := HashDir(&b, t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if a.String() != b.String() || !strings.Contains(a.String(), "a.txt") {
		t.Errorf("an absolute directory isn't hashed where it is, alike from any suite:\n%s\n%s", a.String(), b.String())
	}
}
