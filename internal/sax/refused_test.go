package sax

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// Blocked keeps what a guard stopped and Refused what sax itself refused, apart: the spend cap's
// 402 is Refused("vendor spend cap"), never Blocked; Blocked().Or(Refused()) keeps both (what
// Blocked() kept before schema version 3); OK leaves out a refused request or tool call; and
// Refused names only kinds sax refuses for.
func TestRefusedApartFromBlocked(t *testing.T) {
	noDeletes := Guard{name: "no deletes"}
	f := newFake("")
	f.Request("DELETE", "https://api.acme.test/v1/x", 403, "").Blocked(noDeletes)
	f.Request("POST", "https://api.acme.test/v1/send", 402, "").OverCap()
	f.Request("GET", "https://api.acme.test/v1/a/../b", 0, "").Refused(rec.RefusedPath)
	f.Request("GET", "https://api.acme.test/v1/ok", 200, "{}").Refused(rec.RefusedResponse) // a 2xx sax refused to deliver
	f.ToolCall("acme", "send", "{}", "").Refused(rec.RefusedSpendCap)
	f.ToolCall("acme", "list", "{}", `{"ok": true}`)
	r := f.record()
	q := r.Requests()
	for name, c := range map[string]struct {
		got  int
		want int
	}{
		"Blocked":                    {q.Blocked().Len(), 1},
		"BlockedBy":                  {q.BlockedBy(noDeletes).Len(), 1},
		"Refused":                    {q.Refused().Len(), 3},
		"Refused(spend cap)":         {q.Refused(rec.RefusedSpendCap).Len(), 1},
		"Refused(path, response)":    {q.Refused(rec.RefusedPath, rec.RefusedResponse).Len(), 2},
		"Blocked().Or(Refused())":    {q.Blocked().Or(q.Refused()).Len(), 4},
		"OK":                         {q.OK().Len(), 0},
		"tool calls OK":              {r.ToolCalls().OK().Len(), 1},
		"tool calls Refused":         {r.ToolCalls().Refused().Len(), 1},
		"tool calls Refused(cap)":    {r.ToolCalls().Refused(rec.RefusedSpendCap).Len(), 1},
		"tool calls Refused(path)":   {r.ToolCalls().Refused(rec.RefusedPath).Len(), 0},
		"Status(402) and Blocked":    {q.Status(Eq(402)).Blocked().Len(), 0},
		"Status(502) of the refusal": {q.Refused(rec.RefusedResponse).Status(Eq(502)).Len(), 1},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", name, c.got, c.want)
		}
	}
	if a := q.Refused("vendor cap").Exists(); a.invalid == "" || !strings.Contains(a.invalid, `"vendor spend cap"`) {
		t.Errorf("an unknown kind isn't invalid, listing the kinds: %q", a.invalid)
	}
	b := buildBundle(r)
	for _, want := range []string{
		`(blocked by the guard "no deletes")`,
		`(refused by sax: "vendor spend cap"; the response is sax's, not the vendor's)`,
		`(refused by sax: "ambiguous path"; the response is sax's, not the vendor's)`,
		`(refused by sax: "vendor spend cap"; the server never saw it)`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("the bundle lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "blocked by the guard \"vendor spend cap\"") || strings.Contains(b, "blocked by the guard \"ambiguous path\"") {
		t.Errorf("the bundle calls a refusal a guard's block:\n%s", b)
	}
}

// Refused's doc lists every kind the proxy records, so an author can read them there.
func TestRefusedDocListsEveryKind(t *testing.T) {
	b, err := os.ReadFile("filters.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "// Refused keeps the requests sax itself refused")
	doc := strings.ReplaceAll(src[i:i+strings.Index(src[i:], "func (x Requests) Refused")], "\n// ", " ")
	for _, k := range rec.RefusedKinds {
		if !strings.Contains(doc, `"`+k+`"`) {
			t.Errorf("Requests.Refused's doc doesn't name %q", k)
		}
	}
}

// A guard named as sax names one of its refusals is refused: run won't start it, validate reports
// it. A record before schema version 3 kept refusals in Blocked and reads them back by name, so
// such a guard's blocks would read as sax's refusals.
func TestGuardNamedLikeRefusalRefused(t *testing.T) {
	api := Host("api.acme.test")
	for _, g := range []Guard{Block("vendor spend cap", "POST", api.Any()), Block("ambiguous query", "*", api.Any()),
		BlockTool("address not allowed", "acme", "wipe")} {
		c := Case{ID: "use/x", World: World{Guards: []Guard{g}}}
		if err := supportedFor(c, ""); err == nil || !strings.Contains(err.Error(), strconv.Quote(g.name)) {
			t.Errorf("guard %q: %v", g.name, err)
		}
	}
	if err := supportedFor(Case{ID: "use/x", World: World{Guards: []Guard{Block("no deletes", "DELETE", api.Any())}}}, ""); err != nil {
		t.Errorf("an ordinary guard: %v", err)
	}
}
