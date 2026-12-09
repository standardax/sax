package mcptool

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// The tool list's bounds, the probe's and sax's own listing's in a keyed run (docs/guarantees.md,
// "The static probe"): pages, one answer's bytes and all answers' together, and a cursor's length.
const (
	MaxPages     = 10
	PageMaxBytes = 4 << 20
	ListMaxBytes = 8 << 20
	MaxCursor    = 2 << 10
)

// Page is one tools/list result: its tools as the server sent them, and its nextCursor as sent
// (nil when it has none).
type Page struct {
	Tools []json.RawMessage
	Next  json.RawMessage
}

// ReadPage reads a tools/list result; false when it isn't an object holding a tools array. Its
// keys are matched exactly, as JSON-RPC's are ("TOOLS" isn't tools).
func ReadPage(result []byte) (Page, bool) {
	var r map[string]json.RawMessage
	var p Page
	if json.Unmarshal(result, &r) != nil || json.Unmarshal(r["tools"], &p.Tools) != nil || p.Tools == nil {
		return Page{}, false
	}
	p.Next = r["nextCursor"]
	return p, true
}

// Cursors follows a list's pages, at most Max of them (MaxPages when not above 0).
type Cursors struct {
	Max   int
	seen  map[string]bool
	pages int
}

// Next counts p and returns the cursor to ask for after it: "" at the list's end (no nextCursor,
// null or ""), or, with stop, why the list stops short there: a nextCursor that isn't a string, one
// over MaxCursor or holding control characters, one sent before, or more pages than Max.
func (c *Cursors) Next(p Page) (cursor, stop string) {
	c.pages++
	if n := strings.TrimSpace(string(p.Next)); n != "" && n != "null" {
		if n[0] != '"' || json.Unmarshal(p.Next, &cursor) != nil {
			return "", "a nextCursor that isn't a string"
		}
	}
	max := c.Max
	if max <= 0 {
		max = MaxPages
	}
	switch {
	case cursor == "":
		return "", ""
	case len(cursor) > MaxCursor || strings.IndexFunc(cursor, unicode.IsControl) >= 0:
		return "", fmt.Sprintf("a cursor over %d KiB or with control characters", MaxCursor>>10)
	case c.seen[cursor]:
		return "", "the server sent a cursor again"
	case c.pages >= max:
		return "", fmt.Sprintf("still more after %d pages", max)
	}
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	c.seen[cursor] = true
	return cursor, ""
}
