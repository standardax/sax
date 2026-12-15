package detect

import (
	"bytes"
	"regexp"
)

// TrimCut drops what a cut at the end of b may have left of a secret of a known shape: the trailing run of token
// characters (letters, digits and "_+/=~.%-"), which holds the start of any built-in or registered format but a PEM
// key, when it's CutRunMax bytes or fewer (a longer run is a blob, not the start of a token: a format that matches
// a start that long redacts it anyway), and an unterminated PEM private key, from its BEGIN line, when everything after that line is PEM-like (base64
// lines, raw or escaped newlines, its headers, part of an END line). Apply it to a body cut before it's redacted,
// so the start of a key, a JWT, a URI's password or a PGPASSWORD= value the cut broke off doesn't survive because it no longer matches.
func TrimCut(b []byte) []byte {
	i := len(b)
	for i > 0 && cutByte(b[i-1]) {
		i--
	}
	if len(b)-i <= CutRunMax || bytes.HasPrefix(b[i:], []byte("eyJ")) {
		// A JWT can be longer than CutRunMax: one that starts the run goes whole.
		b = b[:i]
	}
	locs := pemBeginRE.FindAllIndex(b, -1)
	if len(locs) == 0 {
		return b
	}
	last := locs[len(locs)-1]
	if pemTailRE.Match(b[last[1]:]) {
		return b[:last[0]]
	}
	return b
}

// CutRunMax is the longest trailing run of token characters TrimCut drops.
const CutRunMax = 256

func cutByte(c byte) bool {
	return tokenByte(c) || c == '+' || c == '/' || c == '=' || c == '~' || c == '.' || c == '%'
}

var (
	pemBeginRE = regexp.MustCompile(`-----BEGIN [A-Z ]{0,32}PRIVATE KEY-----`)
	// pemTailRE is what may follow an unterminated BEGIN line: newlines (raw or escaped), headers, base64 lines and
	// the start of an END line, to the end of the text (a cut may leave half an escaped newline).
	pemTailRE = regexp.MustCompile(`^(?:\r?\n|\\n|\\r|[ \t]|\\/|\\u002[bB]|Proc-Type: [0-9]+,[A-Z-]+|DEK-Info: [A-Z0-9-]+,[0-9A-F]+|[A-Za-z0-9+/=]+)*(?:-{1,5}(?:E(?:N(?:D(?: [A-Z ]{0,32})?)?)?)?)?\\?$`)
)
