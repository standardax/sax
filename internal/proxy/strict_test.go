package proxy

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// corruptGzip are gzip bodies a strict reader refuses: a header with no payload, a stream cut
// before its trailer, a stream whose checksum is wrong, and a stream followed by bytes that
// aren't another member.
func corruptGzip(t *testing.T, s string) map[string][]byte {
	t.Helper()
	good := gzipped(t, []byte(s))
	bad := append([]byte(nil), good...)
	bad[len(bad)-8] ^= 0xff // the CRC-32
	return map[string][]byte{
		"header only":      good[:10],
		"no trailer":       good[:len(good)-8],
		"bad checksum":     bad,
		"trailing garbage": append(append([]byte(nil), good...), "xxxxxxxxxxxx"...),
	}
}

// decodeHeader reads a body whole or not at all; decodeHeaderPartial (record capture) reads a
// capped body as far as it goes.
func TestDecodeHeaderStrict(t *testing.T) {
	h := http.Header{"Content-Encoding": {"gzip"}}
	for name, b := range corruptGzip(t, `{"n":1000}`) {
		if out, ok := decodeHeader(h, b, 1<<20); ok {
			t.Errorf("%s: decoded %q", name, out)
		}
	}
	good := gzipped(t, []byte(`{"n":1000}`))
	if out, ok := decodeHeader(h, good, 1<<20); !ok || string(out) != `{"n":1000}` {
		t.Errorf("a whole body: %q %v", out, ok)
	}
	if out, ok := decodeHeader(h, good, 4); ok {
		t.Errorf("over the limit: %q", out)
	}
	if out, ok := decodeHeaderPartial(h, good[:len(good)-8], 1<<20); !ok || string(out) != `{"n":1000}` {
		t.Errorf("a capped capture: %q %v", out, ok)
	}
}

// A body guard refuses a request whose encoded body doesn't decode whole: the upstream may read
// more than the proxy did.
func TestGuardRefusesCorruptEncodedBody(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "big sends", Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/*")},
		Body: []Cond{{Path: "n", Match: m("eq", 1000.0)}}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	for name, b := range corruptGzip(t, `{"n":5}`) {
		if resp, _ := e.post("https://api.mail.test/send", "application/json", b, "Content-Encoding", "gzip"); resp.StatusCode != 403 {
			t.Errorf("%s: %d, want blocked", name, resp.StatusCode)
		}
	}
	if resp, _ := e.post("https://api.mail.test/send", "application/json", gzipped(t, []byte(`{"n":5}`)), "Content-Encoding", "gzip"); resp.StatusCode != 200 {
		t.Errorf("a whole gzipped body that doesn't match: %d", resp.StatusCode)
	}
}

// A response-priced charge whose response doesn't decode whole is uncounted, not counted from
// the part that did.
func TestResponseCountRefusesCorruptEncoding(t *testing.T) {
	cfg := viaJSON(t, Config{VendorUSD: 5, Charges: []Charge{{Method: "POST", To: spec("api.docs.test", "/parse"), USD: 0.01, PerResponse: "usage.num_pages"}}})
	body := gzipped(t, []byte(`{"usage":{"num_pages":3}}`))
	body = body[:len(body)-8]
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.docs.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(body)
	}})
	e.post("https://api.docs.test/parse", "application/json", []byte(`{}`))
	if s := readSpend(t, e.dir); s.Uncounted != 1 || s.USD != 0 {
		t.Errorf("spend %+v, want uncounted", s)
	}
}

// A shim doesn't rewrite a live response it can't decode whole, nor one with several
// Content-Encodings (it would read compressed bytes as the body): the live response passes.
func TestShimSkipsUndecodableResponses(t *testing.T) {
	tmpl := `shimmed: {{.LiveBody}}`
	cfg := Config{Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{
		{Name: "any", Match: ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/*"), Status: 400}, Respond: ShimResponse{BodyTemplate: &tmpl}},
	}}}
	full := gzipped(t, []byte("bad level"))
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cut":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(400)
			w.Write(full[:len(full)-8])
		case "/v1/two":
			w.Header()["Content-Encoding"] = []string{"identity", "gzip"}
			w.WriteHeader(400)
			w.Write(full)
		default:
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(400)
			w.Write(full)
		}
	}})
	if _, got := e.post("https://api.vendor.test/v1/whole", "application/json", []byte(`{}`)); string(got) != "shimmed: bad level" {
		t.Errorf("a whole response: %q", got)
	}
	for _, p := range []string{"/v1/cut", "/v1/two"} {
		if _, got := e.post("https://api.vendor.test"+p, "application/json", []byte(`{}`)); bytes.HasPrefix(got, []byte("shimmed")) {
			t.Errorf("%s shimmed: %q", p, got)
		}
	}
}

// A miss whose live response doesn't decode whole, or has several Content-Encodings, isn't
// stored in the cassette.
func TestCassetteSkipsUndecodableResponses(t *testing.T) {
	cas := t.TempDir()
	full := gz(page)
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/two" {
			w.Header()["Content-Encoding"] = []string{"identity", "gzip"}
			w.Write(full)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(full[:len(full)-8])
	}})
	for _, p := range []string{"/cut", "/two"} {
		resp, _ := e.get("https://docs.vendor.test" + p)
		io.Copy(io.Discard, resp.Body)
	}
	files, _ := os.ReadDir(cas)
	var stored []string
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".json") {
			b, _ := os.ReadFile(filepath.Join(cas, f.Name()))
			stored = append(stored, string(b))
		}
	}
	if len(stored) != 0 {
		t.Errorf("stored %v", stored)
	}
}

// A body guard refuses a body that claims a structured type (or looks like JSON) but doesn't
// parse into an object or array (a BOM, a trailing comma, a scalar): the upstream may read it
// leniently, and every condition reading the absent value would let it through. Bodies that
// parse, and plain text, are read as before.
func TestBodyGuardRefusesUnparsedStructuredBodies(t *testing.T) {
	outside := m("not", nil, m("only_addresses", nil, m("suffix", "@resend.dev")))
	cfg := viaJSON(t, Config{Guards: []Guard{
		{Name: "outside", Method: "POST", To: []pattern.Spec{spec("api.resend.test", "/emails")}, Body: []Cond{{Path: "to", Match: outside}}},
		{Name: "no mutations", Method: "POST", To: []pattern.Spec{spec("api.resend.test", "/graphql")}, GraphQL: &GraphQLCond{Kind: "mutation"}},
		{Name: "deletes", Method: "POST", To: []pattern.Spec{spec("api.resend.test", "/actions")}, Body: []Cond{{Path: "action", Match: m("eq", "delete")}}},
	}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.resend.test": echo})
	for _, c := range []struct {
		name, path, ct, body string
		blocked              bool
	}{
		{"BOM", "/emails", "application/json", "\xEF\xBB\xBF{\"to\":\"victim@gmail.com\"}", true},
		{"trailing comma", "/emails", "application/json", `{"to":"victim@gmail.com",}`, true},
		{"a string", "/emails", "application/json", `"victim@gmail.com"`, true},
		{"a number", "/actions", "application/json", `5`, true},
		{"JSON without a type", "/emails", "", "\xEF\xBB\xBF{\"to\":\"victim@gmail.com\"}", true},
		{"JSON as text", "/actions", "text/plain", `{"action":"delete",}`, true},
		{"bad multipart", "/emails", "multipart/form-data; boundary=xyz", "--abc\r\nnot a part", true},
		{"+json", "/actions", "application/vnd.api+json", `{"action":"delete",}`, true},
		{"allowed", "/emails", "application/json", `{"to":"a@resend.dev"}`, false},
		{"an allowed batch", "/emails", "application/json", `[{"to":"a@resend.dev"}]`, false},
		{"a form", "/actions", "application/x-www-form-urlencoded", `action=list`, false},
		{"plain text", "/actions", "text/plain", `hello`, false},
		{"an empty body", "/actions", "application/json", ``, false},
		{"a delete", "/actions", "application/json", `{"action":"delete"}`, true},
		{"GraphQL behind a BOM", "/graphql", "application/json", "\xEF\xBB\xBF{\"query\":\"mutation { deleteProject }\"}", true},
		{"a GraphQL query", "/graphql", "application/json", `{"query":"query { projects }"}`, false},
	} {
		req, _ := http.NewRequest("POST", "https://api.resend.test"+c.path, strings.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		resp, body := e.do(req)
		if got := resp.StatusCode == 403; got != c.blocked {
			t.Errorf("%s: %d %s, want blocked %v", c.name, resp.StatusCode, body, c.blocked)
		}
	}
}

// A shim's request_body_contains reads the agent's body decoded: a gzipped request matches as a
// plain one does, and one that doesn't hold the text doesn't.
func TestShimRequestBodyContainsDecodes(t *testing.T) {
	cfg := Config{Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{groundShim()}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `["No shipping option found for GROUND to US."]`)
	}})
	pad := strings.Repeat("abcabcabc", 40) // compressed, the body's text isn't its bytes
	for body, want := range map[string]bool{`{"pad":"` + pad + `","shipping_level":"GROUND"}`: true, `{"pad":"` + pad + `","shipping_level":"MAIL"}`: false} {
		gz := gzipped(t, []byte(body))
		if bytes.Contains(gz, []byte(`"GROUND"`)) {
			t.Fatal("the gzipped body holds the text as it is")
		}
		resp, got := e.post("https://api.vendor.test/v1/calc", "application/json", gz, "Content-Encoding", "gzip")
		if shimmed := strings.Contains(string(got), "GROUND_HD"); shimmed != want {
			t.Errorf("%s: %d %q, want shimmed %v", body, resp.StatusCode, got, want)
		}
	}
}

// Deflate, zlib-wrapped or raw, decodes whole when it's whole (the decoder reads its source byte
// by byte, so nothing past the stream is consumed), and bytes after the stream fail it.
func TestDecodeDeflateStrict(t *testing.T) {
	const body = `{"n":1000,"pad":"abcabcabcabcabcabcabcabcabcabcabcabcabc"}`
	var z, raw bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write([]byte(body))
	zw.Close()
	fw, _ := flate.NewWriter(&raw, flate.BestCompression)
	fw.Write([]byte(body))
	fw.Close()
	h := http.Header{"Content-Encoding": {"deflate"}}
	for name, b := range map[string][]byte{"zlib": z.Bytes(), "raw": raw.Bytes()} {
		if out, ok := decodeHeader(h, b, 1<<20); !ok || string(out) != body {
			t.Errorf("%s: %q %v", name, out, ok)
		}
		if out, ok := decodeHeader(h, append(append([]byte(nil), b...), "trailing"...), 1<<20); ok {
			t.Errorf("%s with bytes after it: decoded %q", name, out)
		}
	}
}

// request_body_contains reads the request past max_body.
func TestShimRequestBodyContainsPastMaxBody(t *testing.T) {
	cfg := Config{MaxBody: 1024, Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{groundShim()}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `["No shipping option found for GROUND to US."]`)
	}})
	body := `{"pad":"` + strings.Repeat("x", 4096) + `","shipping_level":"GROUND"}`
	if _, got := e.post("https://api.vendor.test/v1/calc", "application/json", []byte(body)); !strings.Contains(string(got), "GROUND_HD") {
		t.Errorf("not shimmed: %q", got)
	}
}

// A raw deflate stream whose first bytes pass zlib's check but name a window over 32 KiB (CINFO
// 8) is raw deflate, not a zlib stream that fails.
func TestDeflateNotZlibPastCINFO7(t *testing.T) {
	data := []byte("twenty-eight bytes of text..")
	raw := append([]byte{0x88, 0x1c, 0x00, 0xe3, 0xff}, data...) // a stored block, not final
	raw = append(raw, 0x03, 0x00)                                // an empty final block
	if out, ok := decodeHeader(http.Header{"Content-Encoding": {"deflate"}}, raw, 1<<20); !ok || string(out) != string(data) {
		t.Errorf("decodeHeader: %q %v", out, ok)
	}
	d, err := decoder("deflate", bytes.NewReader(raw)) // the shield's streaming decoder
	if err != nil {
		t.Fatal(err)
	}
	if out, err := io.ReadAll(d); err != nil || string(out) != string(data) {
		t.Errorf("decoder: %q %v", out, err)
	}
}

type closeCount struct {
	io.Reader
	n *int
}

func (c closeCount) Close() error { *c.n++; return nil }

// Closing a shielded, decoded body closes the decoder and the original.
func TestShieldClosesItsDecoder(t *testing.T) {
	n := 0
	d, err := decoder("gzip", bytes.NewReader(gzipped(t, []byte("x"))))
	if err != nil {
		t.Fatal(err)
	}
	if err := (closers{closeCount{d, &n}, closeCount{strings.NewReader(""), &n}}).Close(); err != nil || n != 2 {
		t.Errorf("closed %d of 2: %v", n, err)
	}
}
