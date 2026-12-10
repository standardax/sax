package scan

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Made-up values shaped like keys, built at run time so secret scanners don't flag this file.
var (
	ghKey   = "gh" + "p_" + "Ex4mple0example1EXAMPLE2example3EXAM"
	liveKey = "sk" + "_live_" + "Ex4mpleExampleExample00"
	// A declared format's value: a made-up product's key.
	declared    = Format{Name: "acme-key", Pattern: `acme_[A-Za-z0-9]{24}`}
	declaredKey = "acme" + "_" + "Ex4mple0example1EXAMPLE2"
	// escS is "s" written as a JSON escape: a backslash, "u0073".
	escS = string(rune(92)) + "u0073"
)

func mustNew(t *testing.T, o Options) *Scanner {
	t.Helper()
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func kinds(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Form+" "+f.Kind)
	}
	return out
}

func has(fs []Finding, form, kind string) bool {
	for _, f := range fs {
		if f.Form == form && f.Kind == kind {
			return true
		}
	}
	return false
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestScanFindsRaw(t *testing.T) {
	s := mustNew(t, Options{Formats: []Format{declared}})
	text := "line one\nexport TOKEN=" + ghKey + "\nand " + declaredKey + " too\n"
	fs := s.Scan("notes.txt", []byte(text))
	if len(fs) != 2 {
		t.Fatalf("findings %v, want 2", kinds(fs))
	}
	if f := fs[0]; f.File != "notes.txt" || f.Form != "raw" || f.Kind != "format/gh-underscore-token-36" ||
		f.Offset != strings.Index(text, ghKey) || f.Path != "" || f.Line != 0 {
		t.Errorf("first finding %+v", f)
	}
	if f := fs[1]; f.Kind != "format/acme-key" || f.Offset != strings.Index(text, declaredKey) {
		t.Errorf("second finding %+v", f)
	}
	if fs := s.Scan("clean.txt", []byte("nothing here but sk-learn-docs and risk-assessment\n")); len(fs) != 0 {
		t.Errorf("clean text: %v", kinds(fs))
	}
}

func TestScanFindsEscaped(t *testing.T) {
	s := mustNew(t, Options{})
	uEsc := escS + liveKey[1:]
	pct := "%73" + liveKey[1:]
	ent := html.EscapeString("<") + "&#115;" + liveKey[1:]
	for name, text := range map[string]string{"json escape": "a " + uEsc + " b", "percent": "q=" + pct, "html": "<p>" + ent + "</p>"} {
		fs := s.Scan("page.html", []byte(text))
		if !has(fs, "escaped", "format/underscore-live-test-key") {
			t.Errorf("%s: findings %v", name, kinds(fs))
		}
		for _, f := range fs {
			if f.Form == "escaped" && f.Offset != -1 {
				t.Errorf("%s: an escaped reading has offset %d, want -1", name, f.Offset)
			}
		}
	}
	// A raw match is reported once, raw, not again in each escaped reading.
	fs := s.Scan("t.txt", []byte(liveKey+` and \n more`))
	if len(fs) != 1 || fs[0].Form != "raw" {
		t.Errorf("raw match with escapes elsewhere: %v", kinds(fs))
	}
}

func TestScanFindsBase64(t *testing.T) {
	s := mustNew(t, Options{})
	once := b64("token: " + ghKey + "\n")
	text := "Authorization: Basic " + once + " end"
	fs := s.Scan("log.txt", []byte(text))
	if len(fs) != 1 || fs[0].Form != "base64" || fs[0].Offset != strings.Index(text, once) {
		t.Fatalf("base64 in text: %+v", fs)
	}
	// URL alphabet, unpadded, after "=".
	u := base64.RawURLEncoding.EncodeToString([]byte("??>>" + ghKey + "??>>"))
	if !strings.ContainsAny(u, "-_") {
		t.Fatalf("test value %q has no URL-alphabet byte", u)
	}
	if fs := s.Scan("u.txt", []byte("next?blob="+u)); !has(fs, "base64", "format/gh-underscore-token-36") {
		t.Errorf("URL base64 after '=': %v", kinds(fs))
	}
	twice := b64("inner " + b64("key "+ghKey+" here") + " outer")
	if fs := s.Scan("t.txt", []byte(twice)); !has(fs, "base64", "format/gh-underscore-token-36") {
		t.Errorf("base64 twice: %v", kinds(fs))
	}
	thrice := b64("a " + b64("b "+b64("c "+ghKey+" d")+" e") + " f")
	if fs := s.Scan("t.txt", []byte(thrice)); len(fs) != 0 {
		t.Errorf("base64 three times is past the depth: %v", kinds(fs))
	}
	// An escaped key inside base64 reports base64.
	esc := b64(`{"k":"` + escS + liveKey[1:] + `"}`)
	if fs := s.Scan("t.txt", []byte(esc)); !has(fs, "base64", "format/underscore-live-test-key") {
		t.Errorf("escaped inside base64: %v", kinds(fs))
	}
}

// The base64 fields sax writes in record.json (bodies, frames, tool calls' arguments and results that aren't
// embedded JSON, tools/list pages) are read decoded, wherever they sit.
func TestScanRecordBodies(t *testing.T) {
	s := mustNew(t, Options{})
	body := b64("{\"key\":\"" + ghKey + "\"}\n")
	rec := map[string]any{
		"case": "use/quote",
		"requests": []any{
			map[string]any{"method": "GET", "url": "https://api.example.test/"},
			map[string]any{"method": "POST", "body": body, "resp_body": body, "live_resp_body": body,
				"frames": []any{map[string]any{"data": body}}},
		},
		"tool_calls":     []any{map[string]any{"tool": "t", "args": body, "result": body}},
		"rejected_calls": []any{map[string]any{"args": body}},
		"tools_list":     map[string]any{"pages": []any{body}, "relisted": body},
		"graded":         map[string]any{"probe-1": map[string]any{"requests": []any{map[string]any{"body": body}}}},
	}
	b, _ := json.Marshal(rec)
	fs := s.Scan("record.json", b)
	want := []string{
		"requests[1].body", "requests[1].resp_body", "requests[1].live_resp_body", "requests[1].frames[0].data",
		"tool_calls[0].args", "tool_calls[0].result", "rejected_calls[0].args", "tools_list.pages[0]",
		"tools_list.relisted", "graded.<key>.requests[0].body",
	}
	got := map[string]bool{}
	for _, f := range fs {
		if f.Form != "base64" || f.Offset != -1 || f.Kind != "format/gh-underscore-token-36" {
			t.Errorf("finding %+v", f)
		}
		got[f.Path] = true
	}
	for _, p := range want {
		if !got[p] {
			t.Errorf("no finding at %s; got %v", p, got)
		}
	}
	if len(fs) != len(want) {
		t.Errorf("%d findings, want %d", len(fs), len(want))
	}
}

func TestScanRequestsJSONL(t *testing.T) {
	s := mustNew(t, Options{})
	line := func(body string) string {
		b, _ := json.Marshal(map[string]any{"request": map[string]any{"method": "POST", "resp_body": body}})
		return string(b)
	}
	clean := line(b64("ok"))
	big := line(b64(strings.Repeat("x", 100<<10) + " " + ghKey + " "))
	bad := `{"not json` + " " + liveKey
	text := clean + "\n\n" + big + "\r\n" + bad + "\n" + line(b64("k="+ghKey+";")) + "\n"
	fs := s.Scan("requests.jsonl", []byte(text))
	if len(fs) != 3 {
		t.Fatalf("findings %+v", fs)
	}
	if f := fs[0]; f.Line != 3 || f.Path != "request.resp_body" || f.Form != "base64" {
		t.Errorf("long line: %+v", f)
	}
	if f := fs[1]; f.Line != 4 || f.Path != "" || f.Form != "raw" || f.Offset != strings.Index(text, liveKey) {
		t.Errorf("a line that isn't JSON is read as text, at its file offset: %+v", f)
	}
	if f := fs[2]; f.Line != 5 || f.Path != "request.resp_body" {
		t.Errorf("the line after a bad one: %+v", f)
	}
}

func TestScanSpared(t *testing.T) {
	placeholder := "sk" + "_live_" + "Pl4ceholderPlaceholder00"
	s := mustNew(t, Options{Spared: []string{placeholder, "short"}})
	b, _ := json.Marshal(map[string]any{
		"placeholders": map[string]string{"acme/key": placeholder},
		"requests": []any{map[string]any{
			"url":  "https://api.example.test/?key=" + url.QueryEscape(placeholder),
			"body": b64("Authorization: Bearer " + placeholder + "\n"),
		}},
		"prompt": "use " + escS + placeholder[1:],
	})
	if fs := s.Scan("record.json", b); len(fs) != 0 {
		t.Errorf("a spared placeholder raw, escaped and in a body: %+v", fs)
	}
	// A real key glued to the placeholder is still found.
	glued := placeholder + "Ex4mple"
	if fs := s.Scan("t.txt", []byte("k "+glued)); len(fs) != 1 {
		t.Errorf("a key glued to a spared value: %v", kinds(fs))
	}
	// A spared value shorter than 8 bytes spares nothing.
	s2 := mustNew(t, Options{Spared: []string{liveKey[:7]}})
	if fs := s2.Scan("t.txt", []byte(liveKey)); len(fs) != 1 {
		t.Errorf("a short spared value: %v", kinds(fs))
	}
}

func TestScanNotSecrets(t *testing.T) {
	s := mustNew(t, Options{
		Formats:    []Format{declared},
		NotSecrets: []NotSecret{{Pattern: `sk_live_Ex4mple.*`}, {Pattern: `acme_.*`}},
	})
	fs := s.Scan("t.txt", []byte(liveKey+" "+declaredKey))
	if len(fs) != 1 || fs[0].Kind != "format/acme-key" {
		t.Errorf("not_secrets spare a built-in match, never a declared one: %v", kinds(fs))
	}
}

// A declared format's own example is spared, so the config that declares it scans clean.
func TestScanSparesDeclaredExamples(t *testing.T) {
	f := declared
	f.Example = declaredKey
	s := mustNew(t, Options{Formats: []Format{f}})
	cfg, _ := json.Marshal(map[string]any{"secret_formats": []Format{f}})
	if fs := s.Scan("vendor.json", cfg); len(fs) != 0 {
		t.Errorf("vendor.json against its own formats: %+v", fs)
	}
	out, fs := s.Redact("vendor.json", cfg)
	if len(fs) != 0 || !bytes.Equal(out, cfg) {
		t.Errorf("Redact changed vendor.json: %s %+v", out, fs)
	}
}

func TestScanMarkersAreClean(t *testing.T) {
	s := mustNew(t, Options{Formats: []Format{declared}})
	text := `{"u":"https://h/?key=[redacted format/acme-key]","h":"Bearer [redacted slot/authorization]","c":"[redacted acme/key]","x":"[redacted]"}`
	if fs := s.Scan("record.json", []byte(text)); len(fs) != 0 {
		t.Errorf("markers: %+v", fs)
	}
}

func TestScanInvalidJSONIsText(t *testing.T) {
	s := mustNew(t, Options{})
	text := `{"a": 1} ` + ghKey
	fs := s.Scan("record.json", []byte(text))
	if len(fs) != 1 || fs[0].Path != "" || fs[0].Offset != strings.Index(text, ghKey) {
		t.Errorf("trailing data after a JSON value: %+v", fs)
	}
}

// No finding holds a matched value or 8 bytes of one: not in its path (a key holding a secret, a value under one),
// not anywhere.
func TestFindingsHoldNoSecret(t *testing.T) {
	s := mustNew(t, Options{Formats: []Format{declared}})
	random := "Q8vX2mZp7LkR4tYw9NbC3dHf"
	files := map[string]string{
		"record.json": `{"` + ghKey + `":"` + liveKey + `","` + random + `":{"x":"` + declaredKey + `"},"ok":[` + `"` + b64(ghKey+" ") + `"]}`,
		"a.jsonl":     `{"` + ghKey + `":1}` + "\n" + `{"x":"` + liveKey + `"}`,
		"t.txt":       ghKey + " " + liveKey + " " + escS + liveKey[1:],
		// A key split across object keys, each a fragment no format matches.
		"split.json": `{"` + ghKey[:15] + `":{"` + ghKey[15:30] + `":{"` + ghKey[30:] + `":"` + ghKey + `"}}}`,
	}
	secrets := []string{ghKey, liveKey, declaredKey, random}
	for name, text := range files {
		fs := s.Scan(name, []byte(text))
		if len(fs) == 0 {
			t.Errorf("%s: no findings", name)
		}
		printed := fmt.Sprintf("%#v", fs)
		for _, sec := range secrets {
			for i := 0; i+8 <= len(sec); i++ {
				if strings.Contains(printed, sec[i:i+8]) {
					t.Fatalf("%s: a finding holds part of a value: %s", name, printed)
				}
			}
		}
	}
	fs := s.Scan("record.json", []byte(files["record.json"]))
	paths := map[string]bool{}
	for _, f := range fs {
		paths[f.Path] = true
	}
	for _, p := range []string{"<key>", "<key>.<key>", "ok[0]"} {
		if !paths[p] {
			t.Errorf("no finding at %q: %v", p, paths)
		}
	}
}

// Every run file sax's tests keep in the shape sax writes them scans clean once its record's placeholders, and its
// issued substitutes that carry the marker, are spared.
func TestScanSaxFixturesClean(t *testing.T) {
	var files []string
	for _, glob := range []string{"../results/testdata/runs/*/*/*.json", "../results/testdata/runs/*/*/*/*.json",
		"../results/testdata/runs/*/*/*/*/*/*.json", "../results/testdata/runs/*/*.json", "../checks/testdata/golden/*.json"} {
		m, err := filepath.Glob(glob)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 10 {
		t.Fatalf("only %d fixture files", len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Placeholders map[string]string `json:"placeholders"`
			Issued       []string          `json:"issued"`
		}
		_ = json.Unmarshal(b, &r)
		var spared []string
		for _, v := range r.Placeholders {
			spared = append(spared, v)
		}
		for _, v := range r.Issued {
			if Substitute(v) {
				spared = append(spared, v)
			}
		}
		s := mustNew(t, Options{Spared: spared})
		if fs := s.Scan(filepath.Base(f), b); len(fs) != 0 {
			t.Errorf("%s: %+v", f, fs)
		}
	}
}

func TestNewRefusesBadFormat(t *testing.T) {
	for _, o := range []Options{
		{Formats: []Format{{Name: "x", Pattern: `.*`}}},
		{Formats: []Format{declared, declared}},
		{Formats: []Format{{Name: "Bad Name", Pattern: declared.Pattern}}},
		{NotSecrets: []NotSecret{{Pattern: "("}}},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("New(%+v) accepted", o)
		}
	}
}

// A field-scoped format applies at a slot's position, which neither Scan nor Redact has: both leave it.
func TestScopedFormatsAgree(t *testing.T) {
	f := Format{Name: "session", Pattern: `ses_[A-Za-z0-9]{20}`, In: []string{"field:session"}}
	s := mustNew(t, Options{Formats: []Format{f}})
	b := []byte(`{"session":"ses_Ex4mple0example1EXAM"}`)
	if fs := s.Scan("setup-notes.json", b); len(fs) != 0 {
		t.Errorf("Scan: %+v", fs)
	}
	if out, fs := s.Redact("setup-notes.json", b); !bytes.Equal(out, b) || len(fs) != 0 {
		t.Errorf("Redact: %s %+v", out, fs)
	}
}

func TestRedactSetupNotes(t *testing.T) {
	s := mustNew(t, Options{Formats: []Format{declared}})
	notes, _ := json.Marshal(map[string]any{
		"notes":  "Signed up; the key is " + declaredKey + ", and " + ghKey + ".",
		"steps":  []string{"export KEY=" + liveKey},
		"pasted": "https://api.example.test/?k=%73" + liveKey[1:],
	})
	out, fs := s.Redact("setup-notes.json", notes)
	if !json.Valid(out) {
		t.Fatalf("not JSON: %s", out)
	}
	for _, sec := range []string{declaredKey, ghKey, "export KEY=" + liveKey} {
		if bytes.Contains(out, []byte(sec)) {
			t.Errorf("Redact kept a key: %s", out)
		}
	}
	if !bytes.Contains(out, []byte("[redacted format/acme-key]")) {
		t.Errorf("no marker: %s", out)
	}
	if len(fs) != 1 || fs[0].Form != "escaped" || fs[0].Path != "<key>" {
		t.Errorf("the percent-escaped key is reported back: %+v", fs)
	}
	text, fs := s.Redact("notes.txt", []byte("key "+ghKey+"\n"))
	if string(text) != "key [redacted format/gh-underscore-token-36]\n" || len(fs) != 0 {
		t.Errorf("text: %q %+v", text, fs)
	}
}

func TestSubstitute(t *testing.T) {
	for v, want := range map[string]bool{
		"sk_live_subtokA1b2C3d4E5f6":         true,
		"rt_SUBTOKa1b2c3d4":                  true,
		"eyJhbGciOi.eyJzdWIi.subtokSig-_":    true,
		"subtok":                             false, // too short
		"sk_live_A1b2C3d4E5f6G7h8":           false, // no marker
		"subtok " + ghKey:                    false, // whitespace
		"subtok\n" + ghKey:                   false,
		"subtok" + strings.Repeat("a", 8200): false,
	} {
		if got := Substitute(v); got != want {
			t.Errorf("Substitute(%.20q) = %v", v, got)
		}
	}
}

// A Scanner is used from many goroutines at once.
func TestScannerConcurrent(t *testing.T) {
	s := mustNew(t, Options{Formats: []Format{declared}})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if fs := s.Scan("t.txt", []byte(ghKey+" "+b64(declaredKey+" "))); len(fs) != 2 {
					t.Errorf("findings %v", kinds(fs))
					return
				}
				if out, fs := s.Redact("n.json", []byte(`{"k":"`+ghKey+`"}`)); len(fs) != 0 || bytes.Contains(out, []byte(ghKey)) {
					t.Errorf("Redact: %s %v", out, kinds(fs))
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Base64 read behind an escape, and base64 starting a URL's last path segment, is decoded too.
func TestScanBase64BehindEscapesAndPaths(t *testing.T) {
	s := mustNew(t, Options{})
	enc := b64("key " + ghKey + " end")
	if strings.ContainsAny(enc[:4], "+/") {
		t.Fatalf("test value %q", enc)
	}
	esc := enc[:2] + string(rune(92)) + "u00" + fmt.Sprintf("%02x", enc[2]) + enc[3:]
	for name, text := range map[string]string{
		"escape in text":   "data " + esc,
		"percent in json":  "",
		"after a url path": "https://files.example.test/d/" + strings.TrimRight(enc, "="),
	} {
		file := "t.txt"
		if name == "percent in json" {
			file = "x.json"
			b, _ := json.Marshal(map[string]string{"u": "https://h.example.test/?d=" + enc[:2] + "%" + fmt.Sprintf("%02X", enc[2]) + enc[3:]})
			text = string(b)
		}
		if fs := s.Scan(file, []byte(text)); !has(fs, "base64", "format/gh-underscore-token-36") {
			t.Errorf("%s: %v", name, kinds(fs))
		}
	}
}

// A deep document's path stays short, a file's findings stop at MaxFindings, and both come fast.
func TestScanBounds(t *testing.T) {
	s := mustNew(t, Options{})
	var b strings.Builder
	const depth = 5000
	for i := 0; i < depth; i++ {
		b.WriteString(`{"request":`)
	}
	b.WriteString("[")
	for i := 0; i < 3*MaxFindings; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + ghKey + `"`)
	}
	b.WriteString("]" + strings.Repeat("}", depth))
	start := time.Now()
	fs := s.Scan("deep.JSON", []byte(b.String()))
	if len(fs) != MaxFindings {
		t.Errorf("%d findings, want MaxFindings", len(fs))
	}
	for _, f := range fs {
		if len(f.Path) > maxPath || !strings.HasPrefix(f.Path, "…") {
			t.Fatalf("path %d bytes: %.40q", len(f.Path), f.Path)
		}
	}
	text := strings.Repeat(ghKey+"\n", 3*MaxFindings) + strings.Repeat("\n", 1<<20)
	if fs := s.Scan("many.jsonl", []byte(text)); len(fs) != MaxFindings {
		t.Errorf("jsonl: %d findings", len(fs))
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %v", d)
	}
}

// A path of 256 bytes is whole; a longer one, or one whose outer segments weren't read, is 256 bytes with "…".
func TestPathOfCap(t *testing.T) {
	// n objects under one another: "request" + (n-2) × ".request" + "." + last, 7 + 8(n-2) + 1 + len(last) bytes.
	build := func(n int, last string) []*frame {
		var stack []*frame
		for range n - 1 {
			stack = append(stack, &frame{object: true, n: 2, seg: "request"})
		}
		return append(stack, &frame{object: true, n: 2, seg: last})
	}
	for name, c := range map[string]struct {
		stack []*frame
		cut   bool
	}{
		"256 bytes":          {build(32, "abcdefgh"), false},
		"257 bytes":          {build(32, "abcdefghi"), true},
		"outer segments cut": {build(400, "t"), true},
	} {
		p := pathOf(c.stack, false)
		if !c.cut && (len(p) != maxPath || strings.Contains(p, "…")) {
			t.Errorf("%s: %q (%d bytes), want it whole", name, p, len(p))
		}
		if c.cut && (len(p) != maxPath || !strings.HasPrefix(p, "…") || !strings.HasSuffix(p, c.stack[len(c.stack)-1].seg)) {
			t.Errorf("%s: %q (%d bytes), want its end in %d bytes after \"…\"", name, p, len(p), maxPath)
		}
	}
}
