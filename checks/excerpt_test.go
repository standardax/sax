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
