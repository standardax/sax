package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
)

// The strip corpus reads the candidate's pages (HTML as text), skills, -files (a file or a folder)
// and shims' bodies.
func TestFixStrip(t *testing.T) {
	pages, skill, file := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "notes.md")
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(pages, "index.html"), "<p>call the ledger endpoint with the account id first</p>")
	write(filepath.Join(skill, "SKILL.md"), "always pass the idempotency key on every payout request")
	write(file, "the settled balance lives under available not pending here")
	body := "use the v2 balances route to read settled funds now"
	s, err := fixStrip([]runner.Page{{Prefix: "https://docs.acme.example/", Dir: pages}}, []runner.Skill{{Name: "pay", Dir: skill}},
		[]runner.File{{Host: file, Dest: "notes.md"}}, []proxy.Shim{{Respond: proxy.ShimResponse{Body: &body}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"call the ledger endpoint with the account id", "always pass the idempotency key on every",
		"the settled balance lives under available not", "use the v2 balances route to read"} {
		if _, n := s.Apply(line); n != 1 {
			t.Errorf("not stripped: %q", line)
		}
	}
}
