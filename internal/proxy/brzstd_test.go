package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

func brotlied(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := brotli.NewWriter(&out)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func zstded(t *testing.T, b []byte, opts ...zstd.EOption) []byte {
	t.Helper()
	w, err := zstd.NewWriter(nil, opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return w.EncodeAll(b, nil)
}

// A deploy client's br-compressed JSON body with the key's placeholder in a declared body field
// (body:adminKey) is swapped: the upstream gets the real key in the decoded body, without the
// Content-Encoding (or a Content-MD5 of the compressed bytes) and with its new length, and the
// record shows nothing unswapped; the run folder never holds the real key.
func TestBrotliBodyPlacementSwapped(t *testing.T) {
	cred := placedCred("body:adminKey")
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	plain := []byte(fmt.Sprintf(`{"adminKey":%q,"modules":[{"path":"a.js","source":"export const x = 1;"}]}`, phKey))
	e.post("https://api.vendor.test/v1/deploy/start_push", "application/json", brotlied(t, plain),
		"Content-Encoding", "br", "Content-Md5", "bWFkZS11cA==")
	r, b := e.last()
	want := strings.Replace(string(plain), phKey, realKey, 1)
	if string(b) != want || r.Header.Get("Content-Encoding") != "" || r.Header.Get("Content-Md5") != "" ||
		r.ContentLength != int64(len(want)) {
		t.Fatalf("upstream got %q (encoding %q, md5 %q, length %d)", b, r.Header.Get("Content-Encoding"), r.Header.Get("Content-Md5"), r.ContentLength)
	}
	if l := e.lines(1); len(l[0].Request.Unswapped) != 0 {
		t.Errorf("unswapped %+v", l[0].Request.Unswapped)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A compressed body (br, zstd, gzip) carrying no placeholder, or one in a field the credential
// doesn't declare, goes upstream byte for byte with its Content-Encoding: only a swap decodes it.
func TestCompressedBodyUnchangedGoesAsSent(t *testing.T) {
	cred := placedCred("body:adminKey")
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, c := range []struct {
		enc  string
		body []byte
	}{
		{"br", brotlied(t, []byte(`{"modules":[]}`))},
		{"zstd", zstded(t, []byte(`{"modules":[]}`))},
		{"gzip", gzipped(t, []byte(`{"other":"`+phKey+`"}`))},
	} {
		e.post("https://api.vendor.test/v1/deploy/start_push", "application/json", c.body, "Content-Encoding", c.enc)
		r, b := e.last()
		if !bytes.Equal(b, c.body) || r.Header.Get("Content-Encoding") != c.enc {
			t.Errorf("%s: upstream got %d bytes, encoding %q", c.enc, len(b), r.Header.Get("Content-Encoding"))
		}
	}
	// The gzip body's undeclared placeholder is recorded where it was, as for a plain body.
	l := e.lines(3)
	if got := l[2].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("vendor", "key", "body:other", rec.UnswappedUndeclared)}) {
		t.Errorf("gzip's undeclared placeholder: %+v", got)
	}
}

// An ingest client's zstd-compressed JSON POST to a dataset's ingest endpoint passes a guard on
// DELETE /v1/datasets/*: its body decodes, so it isn't read as possibly any method. The same
// body carrying a method override, and one that doesn't decode, are still blocked.
func TestZstdIngestPassesADeleteGuard(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "no dataset deletes", Method: "DELETE", To: []pattern.Spec{spec("api.logs.test", "/v1/datasets/*")}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.logs.test": echo})
	events := []byte(`[{"_time":"2026-12-16T10:00:00Z","level":"info","msg":"started"}]`)
	if resp, b := e.post("https://api.logs.test/v1/datasets/app-logs/ingest", "application/json", zstded(t, events), "Content-Encoding", "zstd"); resp.StatusCode != 200 {
		t.Fatalf("zstd ingest: %d %s", resp.StatusCode, b)
	}
	if _, b := e.last(); !bytes.Equal(b, zstded(t, events)) {
		t.Errorf("the ingest body didn't go as sent")
	}
	for name, body := range map[string][]byte{
		"a method override":   zstded(t, []byte(`{"_method":"DELETE","events":[]}`)),
		"a corrupt zstd body": append([]byte{0x28, 0xb5, 0x2f, 0xfd}, []byte("not a frame")...),
		"plain bytes":         events,
	} {
		if resp, b := e.post("https://api.logs.test/v1/datasets/app-logs/ingest", "application/json", body, "Content-Encoding", "zstd"); resp.StatusCode != 403 {
			t.Errorf("%s: %d %s, want blocked", name, resp.StatusCode, b)
		}
	}
	if resp, b := e.post("https://api.logs.test/v1/datasets/app-logs", "application/x-www-form-urlencoded", brotlied(t, []byte("_method=DELETE")), "Content-Encoding", "br"); resp.StatusCode != 403 {
		t.Errorf("a br form override: %d %s, want blocked", resp.StatusCode, b)
	}
}

// br and zstd decode strictly: a stream that doesn't parse, is cut short, carries bytes after its
// end (short or past a reader's buffer) or asks for a window past the limit fails; one that
// decodes past the limit fails; the held-bytes budget stops a bomb near it.
func TestBrotliZstdFailClosed(t *testing.T) {
	var bigB strings.Builder // ~600 KiB of numbers: several blocks, compressed past a reader's 32 KiB buffer
	for i := 0; bigB.Len() < 600<<10; i++ {
		fmt.Fprintf(&bigB, "%d,", i*7919%1000003)
	}
	big := []byte(bigB.String())
	br, zs := brotlied(t, []byte(`{"n":1}`)), zstded(t, []byte(`{"n":1}`))
	brBig, zsBig := brotlied(t, big), zstded(t, big)
	for _, c := range []struct {
		name, enc string
		b         []byte
	}{
		{"br cut short", "br", br[:len(br)-2]},
		{"br trailing bytes", "br", append(append([]byte{}, br...), "xyz"...)},
		{"br big, trailing bytes", "br", append(append([]byte{}, brBig...), bytes.Repeat([]byte("x"), 40<<10)...)},
		{"br corrupt", "br", []byte("not brotli at all")},
		{"zstd cut short", "zstd", zs[:len(zs)-2]},
		{"zstd trailing bytes", "zstd", append(append([]byte{}, zs...), "xyz"...)},
		{"zstd trailing byte", "zstd", append(append([]byte{}, zs...), 'x')},
		{"zstd big, trailing bytes", "zstd", append(append([]byte{}, zsBig...), bytes.Repeat([]byte("x"), 40<<10)...)},
		{"zstd corrupt", "zstd", []byte("not zstd at all")},
		{"zstd window past 8 MiB", "zstd", zstded(t, make([]byte, 16<<20), zstd.WithWindowSize(64<<20), zstd.WithSingleSegment(false))},
	} {
		if out, err := decodeRequestBody(c.enc, c.b, swapLimit, false, nil); err == nil {
			t.Errorf("%s: decoded %d bytes, want an error", c.name, len(out))
		}
	}
	for _, c := range []struct {
		enc string
		b   []byte
	}{{"br", brBig}, {"zstd", zsBig}} {
		if out, err := decodeRequestBody(c.enc, c.b, swapLimit, false, nil); err != nil || !bytes.Equal(out, big) {
			t.Errorf("%s: a valid stream: %d bytes, %v", c.enc, len(out), err)
		}
		if _, err := decodeRequestBody(c.enc, c.b, int64(len(big))-1, false, nil); !errors.Is(err, errTooLong) {
			t.Errorf("%s: past the limit: %v", c.enc, err)
		}
		if out, err := decodeRequestBody(c.enc, c.b[:len(c.b)/2], int64(len(big)), true, nil); err != nil || len(out) == 0 {
			t.Errorf("%s: a capture cut short decodes as far as it goes: %d bytes, %v", c.enc, len(out), err)
		}
	}
	// Bombs: a few KiB that decode to 40 MiB.
	zeros := make([]byte, 40<<20)
	for _, c := range []struct {
		enc string
		b   []byte
	}{{"br", brotlied(t, zeros)}, {"zstd", zstded(t, zeros)}} {
		if len(c.b) > 1<<20 {
			t.Fatalf("%s: the bomb is %d bytes", c.enc, len(c.b))
		}
		if _, err := decodeRequestBody(c.enc, c.b, swapLimit, false, nil); !errors.Is(err, errTooLong) {
			t.Errorf("%s bomb past swapLimit: %v", c.enc, err)
		}
		var used atomic.Int64
		hold := &bodyHold{used: &used, max: 1 << 20}
		if _, err := decodeRequestBody(c.enc, c.b, swapLimit+1, false, hold); !errors.Is(err, errBusy) || !hold.busy {
			t.Errorf("%s bomb against a 1 MiB budget: %v, busy %v", c.enc, err, hold.busy)
		}
		if hold.taken > 1<<20+256<<10 || hold.taken != used.Load() {
			t.Errorf("%s: counted %d (used %d) for a 1 MiB budget", c.enc, hold.taken, used.Load())
		}
	}
	// Responses stay on gzip, deflate and identity: br and zstd aren't read there.
	for _, enc := range []string{"br", "zstd"} {
		if _, ok := contentEncoding(http.Header{"Content-Encoding": {enc}}); ok {
			t.Errorf("a response's %s reads as decodable", enc)
		}
		if _, ok := requestEncoding(http.Header{"Content-Encoding": {enc}}); !ok {
			t.Errorf("a request's %s doesn't read", enc)
		}
		if _, ok := requestEncoding(http.Header{"Content-Encoding": {"gzip, " + enc}}); ok {
			t.Errorf("gzip, %s reads as one coding", enc)
		}
	}
}

// A guard's header condition on Content-Encoding (or Content-MD5) is refused where a credential
// swaps into the body: a swapped compressed body goes without them, after the guards read them.
func TestContentEncodingGuardRefusedWhereBodySwaps(t *testing.T) {
	sw := []BodySwap{{Credential: "vendor", Where: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}}
	for _, h := range []string{"Content-Encoding", "content-md5", "Content-Type"} {
		g := Guard{Name: "g", To: []pattern.Spec{spec("api.vendor.test", "/v1/*")}, Headers: []Cond{{Path: h, Match: m("eq", "br")}}}
		if err := CheckContentTypeGuard(g, sw); err == nil {
			t.Errorf("%s: a condition where the body swaps was allowed", h)
		}
		g.To = []pattern.Spec{spec("api.other.test", "/*")}
		if err := CheckContentTypeGuard(g, sw); err != nil {
			t.Errorf("%s elsewhere: %v", h, err)
		}
	}
}

// A br or zstd decode that can't get a slot within windowWait fails busy, never waits on.
func TestWindowedDecodesWaitBounded(t *testing.T) {
	prev := windowWait
	windowWait = 50 * time.Millisecond
	t.Cleanup(func() { windowWait = prev })
	for i := 0; i < cap(windowedDecodes); i++ {
		windowedDecodes <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(windowedDecodes); i++ {
			<-windowedDecodes
		}
	})
	var used atomic.Int64
	hold := &bodyHold{used: &used, max: 1 << 20}
	if _, err := decodeRequestBody("zstd", zstded(t, []byte(`{"n":1}`)), swapLimit, false, hold); !errors.Is(err, errBusy) || !hold.busy {
		t.Fatalf("err %v, busy %v", err, hold.busy)
	}
}

// A zstd body is read only as exactly one frame from its first byte to its last: a skippable frame
// before or after it, or a second frame, holds bytes a server reading the body some other way sees,
// so it's unreadable, and a guard on the host blocks it.
func TestZstdOnlyOneFrame(t *testing.T) {
	one := zstded(t, []byte(`{"events":[]}`))
	skippable := append([]byte{0x50, 0x2a, 0x4d, 0x18, 14, 0, 0, 0}, "_method=DELETE"...)
	for name, b := range map[string][]byte{
		"a skippable frame first": append(append([]byte{}, skippable...), one...),
		"a skippable frame after": append(append([]byte{}, one...), skippable...),
		"a second frame":          append(append([]byte{}, one...), zstded(t, []byte("_method=DELETE"))...),
	} {
		if out, err := decodeRequestBody("zstd", b, swapLimit, false, nil); err == nil {
			t.Errorf("%s: decoded %q", name, out)
		}
	}
	if end, ok := zstdFrameEnd(one); !ok || end != len(one) {
		t.Fatalf("one frame ends at %d of %d (%v)", end, len(one), ok)
	}
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.logs.test", "/v1/*")}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.logs.test": echo})
	b := append(append([]byte{}, one...), skippable...)
	if resp, body := e.post("https://api.logs.test/v1/datasets/x", "application/x-www-form-urlencoded", b, "Content-Encoding", "zstd"); resp.StatusCode != 403 {
		t.Errorf("a hidden override after the frame: %d %s, want blocked", resp.StatusCode, body)
	}
}

// A br body isn't read where a guard, a charge or a remote MCP server reads bodies: brotli's
// metadata blocks carry bytes its decoder drops, so a guard there blocks it as unreadable; where
// nothing reads bodies it's read (and swapped: TestBrotliBodyPlacementSwapped).
func TestBrotliUnreadWherePoliced(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.logs.test", "/v1/*")}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.logs.test": echo, "api.other.test": echo})
	b := brotlied(t, []byte(`{"events":[]}`))
	if resp, body := e.post("https://api.logs.test/v1/datasets/x/ingest", "application/json", b, "Content-Encoding", "br"); resp.StatusCode != 403 {
		t.Errorf("br on a guarded host: %d %s, want blocked", resp.StatusCode, body)
	}
	if resp, body := e.post("https://api.other.test/v1/x", "application/json", b, "Content-Encoding", "br"); resp.StatusCode != 200 {
		t.Errorf("br elsewhere: %d %s", resp.StatusCode, body)
	}
	for _, c := range []Config{
		{Guards: []Guard{{Name: "g", To: []pattern.Spec{spec("api.logs.test", "/*")}}}},
		{Charges: []Charge{{To: spec("api.logs.test", "/*"), USD: 1}}},
		{MCP: []MCPServer{{Name: "m", Endpoint: &pattern.Spec{Host: "api.logs.test", Path: "/mcp"}}}},
	} {
		if !c.policedHost("api.logs.test") || c.policedHost("api.other.test") {
			t.Errorf("policedHost %+v", c)
		}
	}
}

// The harness's own br and zstd bodies (its model calls) aren't decoded: they never wait for a
// decode slot or take the budget the agent's bodies need.
func TestHarnessCompressedBodiesNotDecoded(t *testing.T) {
	prev := windowWait
	windowWait = 20 * time.Millisecond
	t.Cleanup(func() { windowWait = prev })
	e := newEnv(t, Config{HarnessHosts: []string{"api.model.test"}}, map[string]http.HandlerFunc{"api.model.test": echo})
	for i := 0; i < cap(windowedDecodes); i++ {
		windowedDecodes <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(windowedDecodes); i++ {
			<-windowedDecodes
		}
	})
	for _, c := range []struct {
		enc string
		b   []byte
	}{{"br", brotlied(t, []byte(`{"model":"m"}`))}, {"zstd", zstded(t, []byte(`{"model":"m"}`))}} {
		if resp, body := e.post("https://api.model.test/v1/messages", "application/json", c.b, "Content-Encoding", c.enc); resp.StatusCode != 200 {
			t.Errorf("%s model call with every slot taken: %d %s", c.enc, resp.StatusCode, body)
		}
	}
}

// A host client's compressed body that can't be decoded now (every slot taken) is an error, never
// sent with its placeholders; a swapped one drops the digests of the bytes sent.
func TestSwapTransportCompressedBody(t *testing.T) {
	var got *http.Request
	var gotBody []byte
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{placedCred("body:adminKey")} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		got = r
		gotBody, _ = io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
	})}
	plain := []byte(fmt.Sprintf(`{"adminKey":%q}`, phKey))
	post := func() (*http.Response, error) {
		req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/push", bytes.NewReader(zstded(t, plain)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "zstd")
		req.Header.Set("Content-Digest", "sha-256=:bWFkZS11cA==:")
		return tr.RoundTrip(req)
	}
	if _, err := post(); err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(string(plain), phKey, realKey, 1); string(gotBody) != want || got.Header.Get("Content-Encoding") != "" || got.Header.Get("Content-Digest") != "" {
		t.Fatalf("sent %q (encoding %q, digest %q)", gotBody, got.Header.Get("Content-Encoding"), got.Header.Get("Content-Digest"))
	}
	prev := windowWait
	windowWait = 20 * time.Millisecond
	t.Cleanup(func() { windowWait = prev })
	for i := 0; i < cap(windowedDecodes); i++ {
		windowedDecodes <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(windowedDecodes); i++ {
			<-windowedDecodes
		}
	})
	got = nil
	if _, err := post(); err == nil || got != nil {
		t.Fatalf("busy: err %v, sent %v", err, got != nil)
	}
}
