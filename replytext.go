package sax

import (
	"regexp"
	"strings"
)

// replyText is a reply's text as Replies.Text offers it to a matcher: the raw text, and the plain
// text plainText makes of it. Text, regex and equality matchers match it when either does, so
// Markdown around a value ("`23,907` bytes") never hides it, and Not inverts that one answer. Every
// other matcher reads the raw text (norm), and a custom matcher gets the raw string.
type replyText struct{ raw, plain string }

// rawOf is v with a replyText's raw text in its place: what a matcher that reads no text alternative
// (Present, Chars, Semver, a function of the caller's) reads.
func rawOf(v any) any {
	if t, ok := v.(replyText); ok {
		return t.raw
	}
	return v
}

// either reports whether f holds on the raw text or on the plain text.
func (t replyText) either(f func(s string) bool) bool {
	return f(t.raw) || t.plain != t.raw && f(t.plain)
}

// plainText is s without Markdown's code and emphasis markers: fence lines (``` or ~~~, with any
// info string) dropped and their content kept, backticks removed, and paired emphasis and
// delimiters (***, **, *) removed from a span on one line that starts and ends
// with a non-space, outside a word ("**23,907** bytes", never "2 * 3", "*.json" or "a*b*c"). Each
// line's runs of spaces, tabs and no-break spaces become one space, trimmed; line breaks stay, so
// "." and ^/$ in a regular expression keep to a line as they do in the reply as written. "_" is
// left alone (Python's __init__ and snake_case look like emphasis), and so is strikethrough: "~~$40~~
// $45" must not read as "$40 $45".
func plainText(s string) string {
	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		ln = strings.ReplaceAll(ln, "`", "")
		for _, re := range emphasisREs {
			for prev := ""; prev != ln; {
				prev, ln = ln, re.ReplaceAllString(ln, "${1}${2}${3}")
			}
		}
		lines = append(lines, strings.Join(strings.FieldsFunc(ln, horizontalSpace), " "))
	}
	return strings.Join(lines, "\n")
}

// emphasisREs match a span between paired delimiters, longest first: the delimiter, a non-space,
// anything without the delimiter's character or a line break, a non-space, the delimiter, each side
// bounded by the line's end or a character that is neither a word's nor the delimiter's.
var emphasisREs = func() []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, d := range []string{"***", "**", "*"} {
		q, c := regexp.QuoteMeta(d), regexp.QuoteMeta(d[:1])
		out = append(out, regexp.MustCompile(`(^|[^\pL\pN`+c+`])`+q+`(\S|\S[^`+c+`\n]*?\S)`+q+`($|[^\pL\pN`+c+`])`))
	}
	return out
}()

// horizontalSpace is a space, a tab or a no-break space: what plainText collapses within a line.
func horizontalSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\u00a0' || r == '\u202f' || r == '\u2009'
}
