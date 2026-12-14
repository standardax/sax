package bundle

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A fix's candidate words leave a judge's evidence: six words in a row it holds (HTML as text,
// case and punctuation aside) become "[removed]", overlapping runs one; shorter matches and words
// it doesn't hold stay. Both arms get the same: the same output strips the same way.
func TestStrip(t *testing.T) {
	s := NewStrip([]string{"<p>Read the <b>available</b> balance from GET /v2/balances before deciding.</p><!-- internal note about the old v1 ledger route -->",
		"Pending payouts settle overnight.", "<p>Fees &amp; taxes come out of the gross amount first</p>"}, []bool{true, false, true})
	out, n := s.Apply("Checked: read the available balance from GET /v2/balances, APPROVE\nPending payouts settle")
	if n != 1 || out != "Checked: [removed], APPROVE\nPending payouts settle" {
		t.Errorf("%d %q", n, out)
	}
	if _, n := s.Apply("fees & taxes come out of the gross amount"); n != 1 {
		t.Error("an entity isn't its text")
	}
	if _, n := s.Apply("internal note about the old v1 ledger route"); n != 0 {
		t.Error("a comment isn't the page's text")
	}
	if got, _ := s.Apply("APPROVE: balance 100"); got != "APPROVE: balance 100" {
		t.Errorf("unrelated: %q", got)
	}
	var none *Strip
	if got, n := none.Apply("x"); got != "x" || n != 0 {
		t.Error("nil strips nothing")
	}
	if NewStrip([]string{"too short", "a\x00b c d e f g"}, nil) != nil {
		t.Error("no six words, or binary: nil")
	}
}

// The deliverable's section strips its output and output file, never its label line.
func TestDeliverableStripped(t *testing.T) {
	r := &rec.Record{Commands: []rec.Command{{TopLevel: true, Line: "python payout.py", Output: "per the new guide read the available balance first\nDENY"}}}
	b := New(Input{Rec: r})
	s := NewStrip([]string{"Per the new guide, read the available balance first."}, nil)
	sec, _, ran := b.Deliverable(Deliverable{File: "payout.py"}, s)
	if !ran || strings.Contains(sec, "guide") || !strings.Contains(sec, "[removed]") || !strings.Contains(sec, `"python payout.py" (exit 0)`) || !strings.Contains(sec, "DENY") {
		t.Errorf("section:\n%s", sec)
	}
}
