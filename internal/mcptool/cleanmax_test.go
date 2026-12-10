package mcptool

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// CleanMax keeps Clean's rune filter, turns newlines and tabs into spaces, and cuts at a byte cap on
// a rune boundary, with no ellipsis; Clean keeps its 80-rune cut.
func TestCleanMax(t *testing.T) {
	in := "Title\n\twith ‮RTL​ and \x1b[31mANSI\x1b[0m"
	if got, want := CleanMax(in, 200), "Title with RTL and [31mANSI[0m"; got != want {
		t.Errorf("CleanMax = %q, want %q", got, want)
	}
	cut := CleanMax(strings.Repeat("é", 10), 5) // 2 bytes a rune: 5 bytes holds 2 runes
	if cut != "éé" || !utf8.ValidString(cut) {
		t.Errorf("rune boundary: %q", cut)
	}
	if got := CleanMax("abcdef", 3); got != "abc" {
		t.Errorf("byte cap: %q", got)
	}
	if got := Clean(strings.Repeat("a", 100)); got != strings.Repeat("a", 80)+"…" {
		t.Errorf("Clean changed: %q", got)
	}
	if got := CleanMax("  lead and trail  ", 100); got != "lead and trail" {
		t.Errorf("spaces: %q", got)
	}
}
