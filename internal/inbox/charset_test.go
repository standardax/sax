package inbox

import (
	"strings"
	"testing"
)

// Bodies and header words in windows-1252 are decoded; a multipart without a boundary is kept
// whole as an attachment instead of failing the message.
func TestParseRawCharsetsAndBoundaryless(t *testing.T) {
	raw := "From: a@x.test\r\nTo: b@x.test\r\nSubject: =?windows-1252?Q?Caf=E9_=93ok=94?=\r\n" +
		"Content-Type: text/plain; charset=windows-1252\r\n\r\nPrice \x80" + "5 \x93quoted\x94 \x81\r\n"
	m, err := ParseRaw([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Café “ok”" {
		t.Errorf("subject %q", m.Subject)
	}
	if !strings.Contains(m.Text, "Price €5 “quoted” \u0081") {
		t.Errorf("text %q", m.Text)
	}
	raw = "From: a@x.test\r\nTo: b@x.test\r\nSubject: s\r\nContent-Type: multipart/mixed\r\n\r\nno boundary here\r\n"
	m, err = ParseRaw([]byte(raw))
	if err != nil {
		t.Fatalf("a multipart without a boundary: %v", err)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].ContentType != "multipart/mixed" {
		t.Errorf("attachments %+v", m.Attachments)
	}
}
