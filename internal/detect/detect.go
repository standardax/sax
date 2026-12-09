// Package detect finds the secrets in a piece of text a run keeps, by fixed, deterministic detectors: the exact
// values sax holds, the tokens the proxy swaps, built-in token formats (formats.json), formats a suite registers
// (Format), and later the value in a secret slot. Nothing is learned from what the agent sends or gets.
//
// A Detector returns Spans; a Set runs its detectors in order and merges what they find (Set.Spans): it drops spans
// out of bounds, spans of a format or slot over a marker sax emits or within a value it keeps, and candidates known
// spans cover, then joins overlaps and reports a loud candidate as a Finding. Registered patterns pass a validator
// (Format.Validate) that keeps them to a token alphabet, so a format can never take whitespace, a quote, a shell
// metacharacter, a host or a later path segment.
//
// The package imports only the standard library: internal/redact builds on it.
package detect

import (
	"fmt"
	"regexp"
)

// MinLen is the shortest secret value: a value shorter isn't redacted, and a registered pattern's shortest match is
// at least this long. internal/redact's MinLen is the same.
const MinLen = 8

// Redacted is the marker with no kind, which a Span with no Kind and no Replace becomes.
const Redacted = "[redacted]"

// Where is the kind of position text has in what a run keeps.
type Where int

// The kinds of position.
const (
	Text     Where = iota // free text: a transcript, a command, a text body, a file
	Header                // an HTTP header's value
	Field                 // a JSON member's or a form or multipart field's value
	Query                 // a URL query parameter's value
	Userinfo              // a URL's userinfo
	Env                   // an environment variable's value
	Path                  // one segment of a URL's path
	Body                  // a whole HTTP body or WebSocket message: a JSON document and SSE data lines' JSON are read structured
	Form                  // a whole form body (its Content-Type says so): its pairs are read structured
)

var whereNames = [...]string{"text", "header", "field", "query", "userinfo", "env", "path", "body", "form"}

// String is the position's kind in lower case, as Format.In names it.
func (w Where) String() string {
	if w < 0 || int(w) >= len(whereNames) {
		return fmt.Sprintf("where(%d)", int(w))
	}
	return whereNames[w]
}

// Position is where text sits: the kind, its slot's name (a header's, a JSON or form field's, a query parameter's,
// a variable's; "" for free text), the exchange's host ("" outside one), and Loud when the text is part of a response
// from the vendor's API, where a candidate that looks random is reported.
type Position struct {
	Where      Where
	Name, Host string
	Loud       bool
}

// Span is a piece of text a detector says is a secret, [Start, End) in bytes. Replace is what it becomes ("" for
// "[redacted " + Kind + "]"); the proxy's placeholders and substitutes set it. Known is false for a candidate: a
// value that only sits where a secret goes. Check, on a candidate, is the value the randomness test reads instead of
// the span's own bytes (a Basic credential's decoded password).
type Span struct {
	Start, End int
	Kind       string
	Replace    string
	Known      bool
	Check      string
}

// Detector finds secrets in text at a position.
type Detector interface {
	Detect(text string, at Position) []Span
}

// Finding is a loud candidate: a value that looks random in a slot of a response from the vendor's API, matching no
// known format. It never holds the value or any part of it: its length and the classes of character it holds.
type Finding struct {
	Where   Where
	Name    string
	Host    string
	Length  int
	Classes string
}

// marker returns the text Span s becomes.
func (s Span) marker() string {
	switch {
	case s.Replace != "":
		return s.Replace
	case s.Kind == "":
		return Redacted
	}
	return "[redacted " + s.Kind + "]"
}

// markerRE matches the shape of every marker sax emits: "[redacted]" and "[redacted <kind>/<name>]".
var markerRE = regexp.MustCompile(`\[redacted(?: ([^\]\s/]+)/([A-Za-z0-9_.-]{1,64}))?\]`)
