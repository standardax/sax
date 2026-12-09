// Package mcptool reads an MCP server's tool list the way a client meets it: the tools' shape
// against the spec's required fields, their names, descriptions, titles and hints, the list's
// size and order, tools that take arbitrary code or requests, and steering wording in their
// descriptions. It is pure: the probe (internal/probe) feeds it the tools it listed, and it sends
// nothing. It imports only the standard library; its check IDs are the catalog's
// (internal/checkcatalog), kept in step by the probe's tests.
package mcptool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The checks' IDs, as the catalog names them.
const (
	IDSchema    = "mcp-tool-schema"
	IDMetadata  = "mcp-tool-metadata"
	IDList      = "mcp-tool-list"
	IDCatchAll  = "mcp-tool-catch-all"
	IDInjection = "mcp-tool-injection"
)

// Status is a Result's outcome, spelled as the probe's statuses are.
type Status string

// The statuses a Result can have.
const (
	Pass       Status = "pass"
	Fail       Status = "fail"
	Fact       Status = "fact"
	NotSettled Status = "not_settled" // nothing failed in a partial list: a pass can't be shown
	NotChecked Status = "not_checked"
)

// Hard reports whether a check's failure is a definite blocker: a list a client's validation
// refuses whole. The others are Facts.
func Hard(id string) bool { return id == IDSchema }

// Result is one check's outcome. Summary and Details hold server text only sanitized (Clean).
type Result struct {
	Check   string
	Status  Status
	Summary string
	Details []string
}

// Annotations are a tool's hints. A nil hint wasn't set, and reads as the spec's default.
type Annotations struct {
	Title                                                        string
	ReadOnlyHint, DestructiveHint, IdempotentHint, OpenWorldHint *bool
}

// ReadOnly is readOnlyHint, false by default.
func (a Annotations) ReadOnly() bool { return a.ReadOnlyHint != nil && *a.ReadOnlyHint }

// Destructive is destructiveHint, true by default; a read-only tool is never destructive (the
// spec gives destructiveHint meaning only when readOnlyHint is false).
func (a Annotations) Destructive() bool {
	if a.ReadOnly() {
		return false
	}
	return a.DestructiveHint == nil || *a.DestructiveHint
}

// Tool is one tool as tools/list gave it. Fields of the wrong JSON type are left empty; Raw
// keeps the tool as listed, for the shape check and the list's size.
type Tool struct {
	Name, Title, Description  string
	InputSchema, OutputSchema json.RawMessage
	Annotations               Annotations
	Raw                       json.RawMessage
}

// Parse reads a tools/list "tools" array's entries, leniently: an entry that isn't an object is
// a Tool with only Raw set.
func Parse(raw []json.RawMessage) []Tool {
	out := make([]Tool, 0, len(raw))
	for _, r := range raw {
		t := Tool{Raw: r}
		var m map[string]json.RawMessage
		if json.Unmarshal(r, &m) == nil {
			t.Name = str(m["name"])
			t.Title = str(m["title"])
			t.Description = str(m["description"])
			t.InputSchema, t.OutputSchema = present(m["inputSchema"]), present(m["outputSchema"])
			var a map[string]json.RawMessage
			if json.Unmarshal(m["annotations"], &a) == nil {
				t.Annotations = Annotations{Title: str(a["title"]), ReadOnlyHint: boolp(a["readOnlyHint"]),
					DestructiveHint: boolp(a["destructiveHint"]), IdempotentHint: boolp(a["idempotentHint"]),
					OpenWorldHint: boolp(a["openWorldHint"])}
			}
		}
		out = append(out, t)
	}
	return out
}

func str(r json.RawMessage) string {
	var s string
	if json.Unmarshal(r, &s) != nil {
		return ""
	}
	return s
}

func boolp(r json.RawMessage) *bool {
	var b bool
	if isNull(r) || json.Unmarshal(r, &b) != nil {
		return nil
	}
	return &b
}

func present(r json.RawMessage) json.RawMessage {
	if isNull(r) {
		return nil
	}
	return r
}

// isNull reports an absent or explicit null value: both read as unset.
func isNull(r json.RawMessage) bool {
	r = bytes.TrimSpace(r)
	return len(r) == 0 || string(r) == "null"
}

// ListInfo is how the list was read.
type ListInfo struct {
	// Pages is how many tools/list pages were read.
	Pages int
	// Partial is why the list is incomplete ("" when every page was read).
	Partial string
	// FirstPage is how many tools the first page held; Relisted is the first page listed again
	// (nil when it wasn't), and RelistFailed why listing it again gave no list.
	FirstPage    int
	Relisted     []Tool
	RelistFailed string
}

// Thresholds past which mcp-tool-list says a list is large.
const (
	ManyTools  = 40
	ManyTokens = 25000
)

// Check runs every check on one list, in the catalog's order: shape, metadata, the list, catch-all
// tools, steering wording.
func Check(tools []Tool, info ListInfo) []Result {
	rs := []Result{schema(tools, info), metadata(tools), list(tools, info), catchAll(tools), injection(tools)}
	if info.Partial != "" {
		note := " (of a partial list: " + info.Partial + ")"
		for i := range rs {
			if rs[i].Status == Fact {
				rs[i].Summary += note
			}
		}
	}
	return rs
}

// CheckOrder reports whether second lists the same names as first in the same order, and what
// differs when it doesn't.
func CheckOrder(first, second []Tool) (same bool, diff string) {
	n := min(len(first), len(second))
	for i := range n {
		if first[i].Name != second[i].Name {
			return false, fmt.Sprintf("tool %d was %s, then %s", i+1, quote(first[i].Name), quote(second[i].Name))
		}
	}
	if len(first) != len(second) {
		return false, fmt.Sprintf("%d tools, then %d", len(first), len(second))
	}
	return true, ""
}

// maxExamples is how many items a detail line names before "and N more".
const maxExamples = 5

// examples joins up to maxExamples items, then says how many more there were.
func examples(items []string) string {
	if len(items) <= maxExamples {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:maxExamples], ", ") + fmt.Sprintf(" and %d more", len(items)-maxExamples)
}

// maxQuote is the most runes of server text a summary or detail quotes.
const maxQuote = 80

// Clean is server text made safe to print on one line: control and format runes (escapes,
// bidirectional overrides, zero-width characters) dropped, whitespace runs one space, and at
// most maxQuote runes.
func Clean(s string) string { return clean(s, maxQuote, -1) }

// CleanMax is Clean's rune filter with a cap of n bytes instead of maxQuote runes, cut on a rune
// boundary, with no ellipsis: for crawled titles and excerpts kept in a file.
func CleanMax(s string, n int) string { return clean(s, -1, n) }

// clean filters s's runes as Clean says, keeping at most maxRunes runes (then "…") or maxBytes
// bytes; -1 for no cap.
func clean(s string, maxRunes, maxBytes int) string {
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar:
			continue
		}
		if maxRunes >= 0 && n >= maxRunes {
			b.WriteString("…")
			break
		}
		add := utf8.RuneLen(r)
		if space {
			add++
		}
		if maxBytes >= 0 && b.Len()+add > maxBytes {
			break
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// quote is server text, cleaned, in double quotes.
func quote(s string) string { return `"` + Clean(s) + `"` }

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
