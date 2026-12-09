package mcptool

import (
	"encoding/json"
	"strings"
	"testing"
)

// ReadPage takes an object with a tools array, its keys matched exactly, and keeps the tools as
// sent: a number past float64 is still a tool.
func TestReadPage(t *testing.T) {
	for _, bad := range []string{`{"TOOLS":[]}`, `{"tools":null}`, `{"tools":{}}`, `[]`, `"x"`, `{}`, ``} {
		if _, ok := ReadPage([]byte(bad)); ok {
			t.Errorf("%s read as a page", bad)
		}
	}
	p, ok := ReadPage([]byte(`{"tools":[{"name":"a","inputSchema":{"type":"object","maximum":1e400}}],"nextCursor":"c"}`))
	if !ok || len(p.Tools) != 1 || !strings.Contains(string(p.Tools[0]), "1e400") || string(p.Next) != `"c"` {
		t.Errorf("page %+v", p)
	}
	if p, ok := ReadPage([]byte(`{"tools":[]}`)); !ok || p.Tools == nil {
		t.Errorf("an empty list: %+v %v", p, ok)
	}
}

// Cursors follows a list's cursors in the bounds all three listings share: the list's end, a
// cursor that isn't a string, too long, with control characters or sent again, and the page cap.
func TestCursors(t *testing.T) {
	page := func(next string) Page { return Page{Next: json.RawMessage(next)} }
	var c Cursors
	if cur, stop := c.Next(page(`"a"`)); cur != "a" || stop != "" {
		t.Errorf("a cursor: %q %q", cur, stop)
	}
	for _, end := range []string{``, `null`, `""`} {
		if cur, stop := (&Cursors{}).Next(page(end)); cur != "" || stop != "" {
			t.Errorf("%s: %q %q", end, cur, stop)
		}
	}
	for next, want := range map[string]string{
		`5`:  "isn't a string",
		`{}`: "isn't a string",
		`"` + strings.Repeat("x", MaxCursor+1) + `"`: "over 2 KiB",
		`"a\u0007"`: "control characters",
	} {
		if cur, stop := (&Cursors{}).Next(page(next)); cur != "" || !strings.Contains(stop, want) {
			t.Errorf("%.20s: %q %q", next, cur, stop)
		}
	}
	if _, stop := c.Next(page(`"a"`)); stop != "the server sent a cursor again" {
		t.Errorf("again: %q", stop)
	}
	c = Cursors{Max: 2}
	c.Next(page(`"a"`))
	if _, stop := c.Next(page(`"b"`)); stop != "still more after 2 pages" {
		t.Errorf("the cap: %q", stop)
	}
	var z Cursors // Max 0 is MaxPages
	for i := range MaxPages - 1 {
		if _, stop := z.Next(page(`"c` + string(rune('a'+i)) + `"`)); stop != "" {
			t.Fatalf("page %d: %q", i+1, stop)
		}
	}
	if _, stop := z.Next(page(`"z"`)); stop != "still more after 10 pages" {
		t.Errorf("the default cap: %q", stop)
	}
}
