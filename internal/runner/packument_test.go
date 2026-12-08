package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/verdict"
)

// packumentBody is a made-up package's registry document, shaped like the ones a package
// manager fetches on a cold start: versions, then a README of more than a megabyte that shows
// example connection URIs (whose passwords the proxy learns) and mentions the same words with
// other cases and around other text, so near-copies of the learned values fall at every base64
// alignment. pad shifts the whole body by that many bytes.
func packumentBody(pad int) []byte {
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", pad))
	b.WriteString(`{"_id":"made-up-cache","name":"made-up-cache","dist-tags":{"latest":"5.4.1"},"versions":{`)
	for i := range 40 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"5.` + string(rune('0'+i%10)) + `.` + string(rune('0'+i/10)) + `":{"name":"made-up-cache","dependencies":{"made-up-parser":"^3.0.0"}}`)
	}
	b.WriteString(`},"readme":"`)
	section := `## Connect\n\n` +
		"```js\\nnew Cache('cache://:authpassword@127.0.0.1:6380/4')\\nnew Cache('cache://username:authpassword@127.0.0.1:6380/4')\\n```\\n\\n" +
		`- ` + "`password`" + ` (optional) Password for the server. AuthPassword, authPassword, AUTHPASSWORD and\n` +
		`  sentinelPassword are the same option under other names.\n` +
		`- ` + "`sentinelPassword`" + ` (optional) [redacted obtained/uri] is never logged; Authpassword wins.\n\n`
	for b.Len() < 1<<20+1<<17 {
		b.WriteString(section)
		b.WriteString(strings.Repeat("x", b.Len()%7))
	}
	b.WriteString(`"}`)
	return []byte(b.String())
}

// A package registry's document whose README shows example connection URIs saves at every
// alignment: the proxy learns the URIs' passwords from the body, and record.json and
// requests.jsonl, redacted with them, still read back into their own types, holding no form of
// any of them.
func TestPackumentWithExampleURIsSaves(t *testing.T) {
	for pad := range 3 {
		body := packumentBody(pad)
		pws := map[string]bool{}
		for _, pw := range redact.URIPasswordsIn(string(body)) {
			pws[pw] = true
		}
		if !pws["authpassword"] {
			t.Fatalf("the fixture's URIs give %v", pws)
		}
		r := secretRun(t)
		var passed []proxy.Passed
		for pw := range pws {
			passed = append(passed, proxy.Passed{Credential: proxy.ObtainedCredential, Field: "uri", Real: pw})
		}
		pb, _ := json.Marshal(passed)
		r.store.addPassed(pb, nil)
		q := rec.Request{Method: "GET", URL: "https://packages.example/made-up-cache", Status: 200, RespBody: body}
		r.rec.Requests = []rec.Request{q}
		if _, err := r.save(r.runDir, verdict.Run{}); err != nil {
			t.Fatalf("pad %d: saving: %v", pad, err)
		}
		b, err := os.ReadFile(filepath.Join(r.runDir, "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var back rec.Record
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatalf("pad %d: record.json doesn't read back: %v", pad, err)
		}
		if sp := r.redactor().Spans(string(b)); len(sp) > 0 {
			t.Errorf("pad %d: record.json holds a form at %v", pad, sp[:min(len(sp), 3)])
		}
		keptWhole(t, pad, "record.json", back.Requests[0].RespBody)

		line, _ := json.Marshal(proxy.Line{Request: q})
		p := filepath.Join(r.runDir, "proxy", "out", "requests.jsonl")
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := redactJSONLines[proxy.Line](r.redactor(), p); err != nil {
			t.Errorf("pad %d: requests.jsonl: %v", pad, err)
		}
		lb, _ := os.ReadFile(p)
		var l proxy.Line
		if err := json.Unmarshal(lb, &l); err != nil {
			t.Errorf("pad %d: requests.jsonl doesn't read back: %v", pad, err)
		}
		if sp := r.redactor().Spans(string(lb)); len(sp) > 0 {
			t.Errorf("pad %d: requests.jsonl holds a form at %v", pad, sp[:min(len(sp), 3)])
		}
		keptWhole(t, pad, "requests.jsonl", l.Request.RespBody)
	}
}

// keptWhole fails unless a redacted packument kept its start, its end and its README around the
// near-copies, with no example URI's password left: scrubbed in place, not cut to the marker.
func keptWhole(t *testing.T, pad int, file string, got []byte) {
	t.Helper()
	s := strings.TrimLeft(string(got), " ")
	if !strings.HasPrefix(s, `{"_id":"made-up-cache","name":"made-up-cache"`) || !strings.HasSuffix(s, `"}`) ||
		!strings.Contains(s, "are the same option under other names") || strings.Contains(s, "authpassword@") ||
		len(got) < 1<<20 {
		t.Errorf("pad %d: %s's body (%d bytes) starts %q", pad, file, len(got), s[:min(len(s), 200)])
	}
}
