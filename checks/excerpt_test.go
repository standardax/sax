package checks

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// An excerpt is one line, without control or format characters (a bidi override) or invalid
// UTF-8, cut at a character's boundary.
func TestExcerpt(t *testing.T) {
	got := excerpt("{\"error\":\r\n  \"bad‮key\x00\xff\",\t\"n\":\""+strings.Repeat("é", 100)+"\"}", 40)
	if strings.ContainsAny(got, "\r\n\t\x00‮") || !utf8.ValidString(got) || len(got) > 40 || !strings.HasPrefix(got, `{"error": "badkey", "n":"é`) {
		t.Errorf("excerpt %q", got)
	}
}

// dropRedirects removes unquoted redirections with their targets, the descriptor duplications
// (2>&1) whole, and leaves quoted ones.
func TestDropRedirects(t *testing.T) {
	for in, want := range map[string]string{
		"-q pay 2>&1":         "-q pay  ",
		"pay > log.txt other": "pay   other",
		`pay 2>"err.log"`:     "pay  ",
		`"pay >= 2" x`:        `"pay >= 2" x`,
		"pay <<< yes":         "pay  ",
		"pay &>> all.log":     "pay  ",
	} {
		if got := dropRedirects(in); strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(want), " ") {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
