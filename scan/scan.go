// Package scan finds secrets of a known shape in the files a run folder holds, by sax's own detectors, for a
// program that reads a run folder as bytes (an indexer, an archive check) and wants to know, before it parses or
// shows anything, whether a file still holds a secret sax should have redacted.
//
// A Scanner looks for sax's built-in secret formats and the formats a config declares (vendor.json's
// secret_formats), spares the values it's given (a run's placeholders and substitutes), and reads each piece of text
// raw, with its escapes decoded (JSON and JavaScript escapes, HTML character references, percent-escapes), and with
// every base64 run in it decoded, twice deep. A .json file is read string by string (object keys and numbers too),
// a .jsonl file line by line: so the base64 bodies record.json and requests.jsonl hold are read decoded. A finding
// says where a match is and which format it has, never a byte of it.
//
// It catches what sax's redaction missed, and a writer's mistakes; against a writer that means to hide a secret it is
// best effort (docs/guarantees.md lists the forms it doesn't read), and what it spares is whatever the caller gives
// it. A file's findings are at most MaxFindings, and a file is read in time linear in its size (to a logarithm),
// unless a declared format's pattern matches "+", "=" or "~": such a format can take time quadratic in a crafted
// file's size, so bound the size of what you scan with one.
//
// The package is pure: it reads only the bytes it's given, and uses no network, environment, file or process. A
// Scanner never changes after New, so one is safe to use from many goroutines.
//
//	s, err := scan.New(scan.Options{Formats: cfg.SecretFormats, Spared: placeholders})
//	for name, b := range files {
//		for _, f := range s.Scan(name, b) {
//			fmt.Println(f.File, f.Line, f.Path, f.Offset, f.Form, f.Kind)
//		}
//	}
package scan

import (
	"errors"
	"strings"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/standin"
)

// Format is a declared secret format, as vendor.json's secret_formats has it: a name, a pattern behind a fixed
// prefix, an optional example. A format scoped to slots or a URL path (In) is accepted by New and never matched:
// Scan reads text with no slots. One scoped to a host (Host) matches everywhere, as in free text.
type Format = detect.Format

// NotSecret is vendor.json's not_secrets entry. Its pattern spares a built-in format's match it matches whole,
// never a declared format's; a slot entry is accepted by New and has no effect.
type NotSecret = detect.NotSecret

// Options are what a Scanner looks for and what it spares.
type Options struct {
	// Formats are the declared formats, besides the built-in ones. No two may share a name.
	Formats []Format
	// NotSecrets spare built-in matches.
	NotSecrets []NotSecret
	// Spared are values left alone, raw or in their escaped spellings: a match lying within one isn't a finding,
	// and one holding one and more besides still is. A value shorter than 8 bytes spares nothing. Each declared
	// format's Example is spared as well, so a config scans clean against its own formats.
	Spared []string
}

// Scanner finds and redacts secrets of a known shape (New).
type Scanner struct {
	set *detect.Set
	red *redact.Redactor
}

// The forms a Finding's match was read in.
const (
	FormRaw     = "raw"     // as the text holds it
	FormEscaped = "escaped" // with its escapes decoded
	FormBase64  = "base64"  // inside a base64 run, decoded (escaped or not inside it)
)

// Finding is one match: where it is and which format it has, never a byte of it. A file holds one Finding for each
// distinct place, form and kind: two matches of one kind in one JSON string are one Finding.
type Finding struct {
	File string // the name Scan was given
	Line int    // the 1-based line of a .jsonl file; 0 otherwise
	// Path is the JSON path of the string holding the match ("requests[3].resp_body", "tools_list.pages[0]"), ""
	// outside JSON, at most 256 bytes (a deeper path keeps its end, after "…"). Only the member names sax writes
	// record.json and requests.jsonl with are shown; any other object key, which a writer may have chosen, is
	// "<key>", and so is a match in a key itself.
	Path string
	// Offset is the match's byte offset in the file when it was read raw outside JSON, the offset of the base64 run
	// holding it when it was read decoded from one, and -1 otherwise (an escaped reading, a JSON string).
	Offset int
	Form   string // FormRaw, FormEscaped or FormBase64
	Kind   string // "format/<id>" for a built-in format, "format/<name>" for a declared one
}

// New builds a Scanner: it refuses a format or not_secrets entry vendor.json's validation would (a pattern without
// a fixed prefix or outside the token alphabet, two formats of one name, a pattern that doesn't compile).
func New(o Options) (*Scanner, error) {
	cfg := detect.Config{Formats: o.Formats, NotSecrets: o.NotSecrets}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var reg detect.Detector
	if len(o.Formats) > 0 {
		d, err := detect.Compile(o.Formats)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, errors.New("scan: the declared formats compiled to nothing")
		}
		reg = d
	}
	spared := append([]string(nil), o.Spared...)
	for _, f := range o.Formats {
		spared = append(spared, f.Example)
	}
	var keep []string
	seen := map[string]bool{}
	for _, v := range spared {
		if len(v) < detect.MinLen {
			continue
		}
		for _, form := range redact.TextForms(v) {
			if len(form) >= detect.MinLen && !seen[form] {
				seen[form] = true
				keep = append(keep, form)
			}
		}
	}
	notSecrets := cfg.NotSecretPatterns()
	return &Scanner{
		set: &detect.Set{Builtin: detect.Builtin(), Registered: reg, NotSecrets: notSecrets, Keep: keep},
		red: redact.New(nil, redact.Options{Formats: true, Registered: reg, NotSecrets: notSecrets, Keep: keep}),
	}, nil
}

// Redact replaces every raw match in b with "[redacted format/<name>]" (a .json file that is valid JSON string by
// string, decoded and written again, so it stays the JSON it was; a .jsonl file line by line; anything else as
// text; name read as Scan reads it), and returns what Scan still finds in the result: escaped and base64 forms,
// which it doesn't rewrite. A caller keeps the result only when those findings are empty.
func (s *Scanner) Redact(name string, b []byte) ([]byte, []Finding) {
	var out []byte
	switch kindOf(name) {
	case jsonLines:
		eachLine(b, func(n, _ int, text []byte, cr string) bool {
			if n > 1 {
				out = append(out, '\n')
			}
			out = append(out, s.redactJSON(text)...)
			out = append(out, cr...)
			return true
		})
	case jsonDoc:
		out = s.redactJSON(b)
	default:
		out = s.red.Bytes(b)
	}
	return out, s.Scan(name, out)
}

func (s *Scanner) redactJSON(b []byte) []byte {
	// Every string at free text, as Scan reads it: a slot-scoped format applies to neither.
	return redact.JSONStrings(b, s.red.String)
}

// Substitute reports whether v is shaped like a substitute sax's proxy issues in place of a real token: 8 to 8,192
// bytes of letters, digits and "._~+/=-", carrying sax's substitute marker. A hex or numeric substitute keeps its
// alphabet and carries no marker, so it isn't one here. For a caller that spares a record's issued substitutes only
// when they carry the marker. It is a test of shape, not of origin: the marker is public, so whoever writes the
// record can make a value that passes, a real token with the marker glued on included. Spare such values only when
// something else vouches for the run (a search for its real values that came back clean).
func Substitute(v string) bool {
	if len(v) < detect.MinLen || len(v) > 8192 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._~+/=-", c) >= 0) {
			return false
		}
	}
	return strings.Contains(strings.ToLower(v), standin.SubMarker)
}
