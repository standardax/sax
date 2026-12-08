package runner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/verdict"
)

// learnedPassword is a URI's password the proxy learned from a page (a docs example), in lowercase.
const learnedPassword = "orchidpass"

// nearCopyBody is a made-up package page whose README holds learnedPassword with its first letter
// capitalized, placed so the value's offset-1 form inside a longer base64 matches the body's
// base64: that form leaves out the first byte's top four bits ('O' and 'o' differ only there).
func nearCopyBody(t *testing.T) []byte {
	t.Helper()
	prefix := `{"name":"@made-up/prompts","readme":"validate(value) { if (value.length < 8) return '`
	for len(prefix)%3 != 1 {
		prefix += " "
	}
	body := []byte(prefix + strings.ToUpper(learnedPassword[:1]) + learnedPassword[1:] + ` must be at least 8 characters.'; }"}`)
	enc := base64.StdEncoding.EncodeToString(body)
	matched := false
	for _, f := range redact.Base64Forms(learnedPassword) {
		if len(f) >= redact.MinLen && strings.Contains(enc, f) {
			matched = true
		}
	}
	if !matched || bytes.Contains(body, []byte(learnedPassword)) {
		t.Fatal("the fixture no longer holds a near-copy whose base64 matches one of the value's forms")
	}
	return body
}

// nearMatchRun is a run that learned learnedPassword, with a record of one request.
func nearMatchRun(t *testing.T, body []byte) *run {
	r := secretRun(t)
	r.store.addPassed([]byte(`[{"credential":"`+proxy.ObtainedCredential+`","field":"uri","real":"`+learnedPassword+`"}]`), nil)
	r.rec.Requests = []rec.Request{{Method: "GET", URL: "https://registry.example/@made-up%2fprompts", Status: 200, RespBody: body}}
	return r
}

// A body holding a near-copy of a value (differing in bits a form inside a longer base64 doesn't
// cover) never has a marker cut into its base64: record.json saves and reads back, holding no form
// of the value anywhere (the near-copy's bytes are replaced, the rest of the body kept), and a body
// holding the value itself is redacted as before.
func TestRecordBodyNearMatchStillSaves(t *testing.T) {
	body := nearCopyBody(t)
	r := nearMatchRun(t, body)
	r.rec.Requests = append(r.rec.Requests, rec.Request{Method: "GET", URL: "https://docs.example/", RespBody: []byte("postgres://app:" + learnedPassword + "@db.example/notes")})
	res, err := r.save(r.runDir, verdict.Run{})
	if err != nil {
		t.Fatalf("saving: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(r.runDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back rec.Record
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("record.json doesn't read back: %v", err)
	}
	got := string(back.Requests[0].RespBody)
	if !strings.HasPrefix(got, `{"name":"@made-up/prompts","readme":"validate(value)`) || !strings.Contains(got, "[redacted]") ||
		!strings.HasSuffix(got, ` at least 8 characters.'; }"}`) {
		t.Errorf("the near-copy's body: %s", got)
	}
	if sp := r.redactor().Spans(string(b)); len(sp) > 0 {
		t.Errorf("record.json holds a form of the value at %v", sp)
	}
	if got := string(back.Requests[1].RespBody); strings.Contains(got, learnedPassword) || !strings.Contains(got, "[redacted obtained/uri]") {
		t.Errorf("the value itself wasn't redacted: %s", got)
	}
	if res.Record == nil {
		t.Error("no record returned")
	}
}

// Any bytes whose base64 holds one of a value's forms at any character offset (a text form such as
// the value itself, its own base64, its base64 inside a longer one), though they hold no copy of
// the value, save and read back, and neither record.json nor a requests.jsonl redacted again holds
// the form.
func TestRecordBodyHoldingAFormInItsBase64(t *testing.T) {
	n := 0
	for _, f := range redact.Forms(learnedPassword) {
		if strings.Trim(f, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/") != "" {
			continue // not in the standard alphabet: it can't appear in JSON's base64
		}
		for off := range 4 {
			s := strings.Repeat("A", off) + f
			s += strings.Repeat("A", (4-len(s)%4)%4)
			body, err := base64.StdEncoding.DecodeString(s)
			if err != nil || !strings.Contains(base64.StdEncoding.EncodeToString(body), f) || bytes.Contains(body, []byte(learnedPassword)) {
				continue
			}
			n++
			r := nearMatchRun(t, body)
			if _, err := r.save(r.runDir, verdict.Run{}); err != nil {
				t.Fatalf("form %q at offset %d: %v", f, off, err)
			}
			var back rec.Record
			b, _ := os.ReadFile(filepath.Join(r.runDir, "record.json"))
			if err := json.Unmarshal(b, &back); err != nil || len(back.Requests) != 1 {
				t.Fatalf("form %q at offset %d: read back %v", f, off, err)
			}
			if sp := r.redactor().Spans(string(b)); len(sp) > 0 {
				t.Errorf("form %q at offset %d: record.json holds a form at %v", f, off, sp)
			}

			line, _ := json.Marshal(proxy.Line{Request: r.rec.Requests[0]})
			p := filepath.Join(r.runDir, "proxy", "out", "requests.jsonl")
			os.MkdirAll(filepath.Dir(p), 0o700)
			if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := redactJSONLines[proxy.Line](r.redactor(), p); err != nil {
				t.Errorf("form %q at offset %d: requests.jsonl: %v", f, off, err)
			}
			got, _ := os.ReadFile(p)
			var l proxy.Line
			if err := json.Unmarshal(got, &l); err != nil {
				t.Errorf("form %q at offset %d: requests.jsonl doesn't read back: %v", f, off, err)
			}
			if sp := r.redactor().Spans(string(got)); len(sp) > 0 {
				t.Errorf("form %q at offset %d: requests.jsonl holds a form at %v", f, off, sp)
			}
		}
	}
	if n < 10 {
		t.Fatalf("only %d cases", n)
	}
}

// The backstop over the JSON still redacts a value inside a base64 string the walk didn't write
// (what a MarshalJSON writes from a field it can't reach), at every alignment.
func TestBackstopStillRedactsUnwalkedBase64(t *testing.T) {
	r := nearMatchRun(t, nil)
	red := r.redactor()
	for off := range 3 {
		enc := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", off) + "uri=" + learnedPassword + ";"))
		v := opaque{s: enc}
		b, err := redactedJSON(red, v, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), enc) || !strings.Contains(string(b), "[redacted obtained/uri]") {
			t.Errorf("offset %d: %s", off, b)
		}
	}
}

// opaque writes a string the walk can't reach (an unexported field).
type opaque struct{ s string }

func (o opaque) MarshalJSON() ([]byte, error) { return json.Marshal(map[string]string{"blob": o.s}) }

func (o *opaque) UnmarshalJSON(b []byte) error {
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	o.s = m["blob"]
	return nil
}

// A JSON Lines line holding a value in a key the line's type doesn't have, or in a repeated key,
// is rewritten without it.
func TestRedactLineDropsUnreadCopies(t *testing.T) {
	r := nearMatchRun(t, nil)
	p := filepath.Join(t.TempDir(), "requests.jsonl")
	in := `{"t":"2026-12-06T00:00:00Z","extra":"` + learnedPassword + `","request":{"method":"GET","url":"https://x.example/` + learnedPassword + `"},"request":{"method":"GET","url":"https://x.example/"}}` + "\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := redactJSONLines[proxy.Line](r.redactor(), p); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), learnedPassword) {
		t.Errorf("the line kept the value: %s", got)
	}
}

// unroundtrip is a line type whose JSON doesn't read back once a marker is in it.
type unroundtrip struct{ s string }

func (u unroundtrip) MarshalJSON() ([]byte, error) { return json.Marshal(map[string]string{"s": u.s}) }

func (u *unroundtrip) UnmarshalJSON(b []byte) error {
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if strings.Contains(m["s"], "[redacted") {
		return errors.New("a marker isn't valid here")
	}
	u.s = m["s"]
	return nil
}

// A line that reads but can't be redacted as a value is still redacted as text, the file is
// rewritten, and the error comes back for the caller to mark the file unsafe.
func TestRedactLineFallsBackToText(t *testing.T) {
	r := nearMatchRun(t, nil)
	p := filepath.Join(t.TempDir(), "lines.jsonl")
	if err := os.WriteFile(p, []byte(`{"s":"uri `+learnedPassword+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := redactJSONLines[unroundtrip](r.redactor(), p)
	if err == nil || !strings.Contains(err.Error(), "line 1 redacted as text") {
		t.Fatalf("error: %v", err)
	}
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), learnedPassword) || !strings.Contains(string(got), "[redacted obtained/uri]") {
		t.Errorf("the line: %s", got)
	}
}

// mixed holds a body the walk redacts and a string it can't reach.
type mixed struct {
	Body  []byte `json:"body"`
	blob  string
	Notes string `json:"notes"`
}

func (m mixed) MarshalJSON() ([]byte, error) {
	type plain mixed
	return json.Marshal(struct {
		plain
		Blob string `json:"blob"`
	}{plain(m), m.blob})
}

func (m *mixed) UnmarshalJSON(b []byte) error {
	type plain mixed
	var v struct {
		plain
		Blob string `json:"blob"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*m = mixed(v.plain)
	m.blob = v.Blob
	return nil
}

// With a walked body holding a near-copy beside a string the walk can't reach holding the value's
// base64 at an odd offset, the body is scrubbed, the string redacted, and nothing holds a form.
func TestBackstopMixedWalkedAndUnwalked(t *testing.T) {
	r := nearMatchRun(t, nil)
	red := r.redactor()
	body := nearCopyBody(t)
	blob := base64.StdEncoding.EncodeToString([]byte("x" + learnedPassword + "y"))
	b, err := redactedJSON(red, mixed{Body: body, blob: blob, Notes: "made-up notes"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if sp := red.Spans(string(b)); len(sp) > 0 {
		t.Errorf("a form is left at %v: %s", sp, b)
	}
	var back mixed
	if err := json.Unmarshal(b, &back); err != nil || !strings.Contains(back.blob, "[redacted obtained/uri]") ||
		!strings.Contains(string(back.Body), "[redacted]") || back.Notes != "made-up notes" {
		t.Errorf("read back %v: %+v", err, back)
	}
}

// scrubBase64 gives up on text it can't decode and on forms it can't clear, writing only the
// marker's encoding then.
func TestScrubBase64Fallback(t *testing.T) {
	red := redact.New([]redact.Set{{{Value: "made-up-value-1"}}}, redact.Options{})
	marker := base64.StdEncoding.EncodeToString([]byte(scrubMarker))
	if got := scrubBase64(red, "made-up-value-1"); got != marker {
		t.Errorf("undecodable: %q", got)
	}
	enc := base64.StdEncoding.EncodeToString([]byte("a made-up-value-1 b"))
	got := scrubBase64(red, enc)
	raw, err := base64.StdEncoding.DecodeString(got)
	if err != nil || strings.Contains(string(raw), "made-up-value-1") || len(red.Spans(got)) > 0 {
		t.Errorf("scrubbed %q (%q, %v)", got, raw, err)
	}
}

// One scrub replaces the bytes under each form with the marker padded to their length modulo 3,
// so the base64 after the last form is the original's from the next 4-character group on, for
// values shorter and longer than the marker, a form of each at every offset, two forms the cover
// merges, two a byte apart, and a form at the body's end, whatever the body's length modulo 3.
func TestScrubBase64KeepsAlignment(t *testing.T) {
	cases := map[string]int{}
	for _, value := range []string{"orchidp1", "orchidpass", "orchidpass77", "orchidpass7777"} {
		red := redact.New([]redact.Set{{{Value: value}}}, redact.Options{})
		// A near-copy: the first letter capitalized, so only forms inside a longer base64 match.
		near := strings.ToUpper(value[:1]) + value[1:]
		for _, layout := range []string{"one", "merged", "close", "end"} {
			for pad := range 6 {
				var body string
				switch layout {
				case "one":
					body = strings.Repeat("p", pad) + "say " + near + " here; " + strings.Repeat("tail text ", 8)
				case "merged":
					body = strings.Repeat("p", pad) + near + near + " " + strings.Repeat("tail text ", 8)
				case "close":
					body = strings.Repeat("p", pad) + near + "," + near + " " + strings.Repeat("tail text ", 8)
				case "end":
					body = strings.Repeat("tail text ", 8) + strings.Repeat("p", pad) + near
				}
				enc := base64.StdEncoding.EncodeToString([]byte(body))
				spans := red.Spans(enc)
				if len(spans) == 0 {
					continue
				}
				cases[layout]++
				got := scrubBase64(red, enc)
				if sp := red.Spans(got); len(sp) > 0 {
					t.Errorf("%s %s pad %d: a form is left at %v", value, layout, pad, sp)
				}
				raw, err := base64.StdEncoding.DecodeString(got)
				if err != nil || string(raw) == scrubMarker || !strings.Contains(string(raw), scrubMarker) {
					t.Errorf("%s %s pad %d: scrubbed to %q (%v)", value, layout, pad, raw, err)
					continue
				}
				if len(raw)%3 != len(body)%3 {
					t.Errorf("%s %s pad %d: length %d, the body's %d (mod 3 differs)", value, layout, pad, len(raw), len(body))
				}
				from := (spans[len(spans)-1][1] + 3) / 4 * 4
				if from < len(enc) && !strings.HasSuffix(got, enc[from:]) {
					t.Errorf("%s %s pad %d: the encoding after the last form changed", value, layout, pad)
				}
			}
		}
	}
	for _, layout := range []string{"one", "merged", "close", "end"} {
		if cases[layout] < 4 {
			t.Errorf("%s: only %d bodies whose base64 holds a form", layout, cases[layout])
		}
	}
}
