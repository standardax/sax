package checkconfig

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The offline precheck: a guard that blocks reading the docs or home page, a pick study's search
// mode on a harness without web search of its own, an unknown harness, expired entries against
// the given day (warnings, which DropExpired removes), and a key of unknown shape (a warning).
func TestPrecheck(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	if ps := c.Precheck([]string{"claude-code", "codex"}, now); len(ps) != 0 {
		t.Fatalf("the example: %+v", ps)
	}
	c.Guards = append(c.Guards, GuardConf{Name: "docs", Method: "GET", URLs: []string{"docs.acme.example/*"}},
		GuardConf{Name: "mcp docs", Method: "*", URLs: []string{"docs.acme.example/*"}, MCPMethods: []string{"tools/call"}})
	c.Recommended[0].Expires = "2026-12-01"
	c.Credential.Example, c.SecretFormats = "", nil
	c.Credential.KeyPrefix = "zz_"
	ps := c.Precheck([]string{"claude-code", "chat", "nope"}, now)
	want := []Problem{
		{Field: "guards[2]", Code: CodeGuardBlocksPages, Message: `guard "docs" blocks GET docs.acme.example/*, a docs host`},
		{Field: "", Code: CodeHarnessUnknown, Message: `"nope" isn't an agent harness sax runs`},
		{Field: "pick.modes", Code: CodeHarnessRefuses, Message: "pick.modes has search, which needs the agent's own web search: chat has none"},
		{Field: "recommended[0]", Code: CodeExpired, Message: "recommended[0] expired on 2026-12-01: skipped (update or remove it in vendor.json)", Warning: true},
	}
	for _, w := range want {
		if !slices.Contains(ps, w) {
			t.Errorf("missing %+v in %+v", w, ps)
		}
	}
	if !slices.ContainsFunc(ps, func(p Problem) bool { return p.Code == CodeKeyShape && p.Field == "credential" && p.Warning }) {
		t.Errorf("no key-shape warning: %+v", ps)
	}
	if got := c.Expired(time.Time{}); got != nil {
		t.Errorf("a zero now expired %+v", got)
	}
	if w := c.DropExpired(now); len(w) != 1 || !strings.Contains(w[0], "recommended[0] expired") || len(c.Recommended) != 0 {
		t.Errorf("DropExpired: %v, recommended %v", w, c.Recommended)
	}
	c.Pick = nil
	if ps := c.HarnessRefusals([]string{"chat"}); len(ps) != 0 {
		t.Errorf("no pick study, refused: %+v", ps)
	}
}
