package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// Made-up secrets: real values must never reach the record.
const (
	realKey    = "REALKEY-7f3a9c1e2b44d0"
	phKey      = "ph_key_000000000000000"
	realSecret = "REALSECRET+x9y8/z7w6=="
	phSecret   = "ph_secret_000000000000"
	realClient = "REALCLIENT-a1b2c3d4e5"
	phClient   = "ph_client_00000000000"
	realCSec   = "REALCSECRET-q1w2e3r4t5"
	phCSec     = "ph_csecret_00000000000"
	realHKey   = "sk-ant-REALHARNESS-0099887766"
	phHKey     = "sk-ant-placeholder-0000000000"
	realSign   = "REALSIGNING-whsec-55aa66bb"
)

// testEnv is a proxy with upstream hosts served by httptest servers.
type testEnv struct {
	t      *testing.T
	p      *Proxy
	dir    string
	client *http.Client
	pool   *x509.CertPool
	proxy  *url.URL
	mu     sync.Mutex
	seen   []*http.Request // upstream requests, with bodies read into seenBody
	bodies [][]byte
}

// newEnv starts upstreams: names ending in ":80" are plain HTTP, others TLS (with HTTP/2).
func newEnv(t *testing.T, cfg Config, hosts map[string]http.HandlerFunc) *testEnv {
	t.Helper()
	e := &testEnv{t: t, dir: t.TempDir()}
	cfg.OutDir = e.dir
	cfg.Listen = "127.0.0.1:0"
	addrs := map[string]string{}
	for name, h := range hosts {
		h := h
		wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if r.ContentLength >= 0 && int64(len(b)) != r.ContentLength {
				t.Errorf("upstream %s: Content-Length %d, body %d bytes", r.Host, r.ContentLength, len(b))
			}
			e.mu.Lock()
			e.seen = append(e.seen, r)
			e.bodies = append(e.bodies, b)
			e.mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(b))
			h(w, r)
		})
		var s *httptest.Server
		if strings.HasSuffix(name, ":80") {
			s = httptest.NewServer(wrapped)
		} else {
			s = httptest.NewUnstartedServer(wrapped)
			s.EnableHTTP2 = true
			s.StartTLS()
			name += ":443"
		}
		t.Cleanup(s.Close)
		addrs[name] = s.Listener.Addr().String()
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = func(f string, a ...any) { t.Logf("proxy: "+f, a...) }
	p.LookupHost = func(context.Context, string) ([]string, error) { return []string{"93.184.215.14"}, nil } // public: the dial filter checks it
	p.Transport = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			real, ok := addrs[addr]
			if !ok {
				return nil, fmt.Errorf("no test host %s", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, real)
		},
		TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
		ForceAttemptHTTP2:  true,
		DisableCompression: true,
	}
	p.strictTransport = p.Transport // the egress-policy header's requests reach the stand-ins too
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	t.Cleanup(func() { p.Shutdown(context.Background()) })
	e.p = p
	var pemBytes []byte
	for i := 0; i < 200; i++ {
		if pemBytes, err = os.ReadFile(filepath.Join(e.dir, "ca.pem")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("ca.pem never appeared")
	}
	e.pool = x509.NewCertPool()
	if !e.pool.AppendCertsFromPEM(pemBytes) {
		t.Fatal("ca.pem doesn't parse")
	}
	e.proxy, _ = url.Parse("http://" + ln.Addr().String())
	e.client = &http.Client{Transport: &http.Transport{
		Proxy:              http.ProxyURL(e.proxy),
		TLSClientConfig:    &tls.Config{RootCAs: e.pool},
		DisableCompression: true,
	}}
	return e
}

func (e *testEnv) do(req *http.Request) (*http.Response, []byte) {
	e.t.Helper()
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp, b
}

func (e *testEnv) get(u string, hdr ...string) (*http.Response, []byte) {
	req, _ := http.NewRequest("GET", u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	return e.do(req)
}

func (e *testEnv) post(u, ct string, body []byte, hdr ...string) (*http.Response, []byte) {
	req, _ := http.NewRequest("POST", u, bytes.NewReader(body))
	req.Header.Set("Content-Type", ct)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	return e.do(req)
}

// last returns the last upstream request and its body.
func (e *testEnv) last() (*http.Request, []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.seen) == 0 {
		e.t.Fatal("no upstream request")
	}
	return e.seen[len(e.seen)-1], e.bodies[len(e.bodies)-1]
}

func (e *testEnv) upstreamCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.seen)
}

// lines waits for n lines in requests.jsonl and returns them.
func (e *testEnv) lines(n int) []Line {
	e.t.Helper()
	var out []Line
	for i := 0; i < 300; i++ {
		out = readLines(e.t, e.dir)
		if len(out) >= n {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("requests.jsonl has %d lines, want %d", len(out), n)
	return nil
}

func readLines(t *testing.T, dir string) []Line {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Line
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var l Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("bad line: %v", err)
		}
		out = append(out, l)
	}
	return out
}

// assertNoSecrets scans requests.jsonl and issued.json, raw and decoded, for real values.
func assertNoSecrets(t *testing.T, dir string, reals ...string) {
	t.Helper()
	var hay []string
	for _, f := range []string{"requests.jsonl", "issued.json"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		hay = append(hay, string(b))
	}
	for _, l := range readLines(t, dir) {
		r := l.Request
		hay = append(hay, string(r.Body), string(r.RespBody), r.URL)
		for _, f := range r.Frames {
			hay = append(hay, string(f.Data))
		}
		for _, h := range []map[string][]string{r.Header, r.RespHeader} {
			for _, vs := range h {
				for _, v := range vs {
					hay = append(hay, v)
					if strings.HasPrefix(strings.ToLower(v), "basic ") {
						d, _ := base64.StdEncoding.DecodeString(v[6:])
						hay = append(hay, string(d))
					}
				}
			}
		}
		if u, err := url.QueryUnescape(r.URL); err == nil {
			hay = append(hay, u)
		}
	}
	for _, real := range reals {
		forms := []string{real, url.QueryEscape(real), jsonEscape(real, true), base64.StdEncoding.EncodeToString([]byte(real))}
		for _, h := range hay {
			for _, f := range forms {
				if strings.Contains(h, f) {
					t.Errorf("the record contains a real value (%d bytes, starting %q)", len(real), real[:6])
				}
			}
		}
	}
}

func spec(host, path string, except ...pattern.Spec) pattern.Spec {
	return pattern.Spec{Host: host, Path: path, Except: except}
}

func staticCred() Credential {
	return Credential{
		Name: "vendor",
		Flow: FlowStatic,
		Parts: map[string]Part{
			"key":    {Placeholder: phKey, Real: realKey, Placement: keyPlaces},
			"secret": {Placeholder: phSecret, Real: realSecret, Placement: secretPlaces},
		},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")},
	}
}

// keyPlaces and secretPlaces are where the tests' static key and secret go: the headers, Basic
// components, query keys and body fields the tests send them in.
var (
	keyPlaces    = []string{"header:Authorization", "header:X-Key", "basic:user", "query:k", "query:key", "query:api_key", "body:k", "body:key", "body:api_key"}
	secretPlaces = []string{"header:X-Secret", "basic:password", "query:s", "body:s"}
	// testPlaces are all of them, and an OAuth client's fields: for fixtures that send a part
	// anywhere a test reads.
	testPlaces    = append(append(slices.Clip(keyPlaces), secretPlaces...), "body:client_id", "body:client_secret")
	harnessPlaces = []string{"header:Authorization", "header:X-Api-Key", "header:X-Goog-Api-Key"}
)

func echo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "ok": true})
}

func TestRecording(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor != 2 {
				t.Errorf("upstream proto %s, want HTTP/2", r.Proto)
			}
			w.Header().Set("X-Upstream", "yes")
			w.WriteHeader(201)
			io.WriteString(w, `{"id":"job-1"}`)
		},
	})
	resp, body := e.post("https://api.vendor.test/v1/jobs?x=1", "application/json", []byte(`{"title":"book"}`), "X-Test", "a")
	if resp.StatusCode != 201 || string(body) != `{"id":"job-1"}` {
		t.Fatalf("got %d %s", resp.StatusCode, body)
	}
	if resp.ProtoMajor != 1 {
		t.Errorf("client got %s, want HTTP/1.1", resp.Proto)
	}
	l := e.lines(1)[0]
	r := l.Request
	if r.Method != "POST" || r.URL != "https://api.vendor.test/v1/jobs?x=1" || r.Status != 201 {
		t.Errorf("line: %+v", r)
	}
	if string(r.Body) != `{"title":"book"}` || string(r.RespBody) != `{"id":"job-1"}` {
		t.Errorf("bodies: %q %q", r.Body, r.RespBody)
	}
	if r.Header["X-Test"][0] != "a" || r.RespHeader["X-Upstream"][0] != "yes" {
		t.Errorf("headers: %v %v", r.Header, r.RespHeader)
	}
	if r.Source != "" || r.Turn != "" || r.At != 0 || r.Harness || r.Blocked != "" || r.Refused != "" || len(r.Using) != 0 {
		t.Errorf("unexpected fields: %+v", r)
	}
	if time.Since(l.T) > time.Minute || l.Truncated != nil {
		t.Errorf("t %v truncated %v", l.T, l.Truncated)
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "requests.jsonl"))
	var m map[string]json.RawMessage
	json.Unmarshal(bytes.SplitN(raw, []byte("\n"), 2)[0], &m)
	var ts string
	json.Unmarshal(m["t"], &ts)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		t.Errorf("t isn't RFC 3339: %q", ts)
	}
}

func TestPlainHTTPAndNotFoundUpstream(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{{
		Name: "plain", Flow: FlowStatic, Parts: map[string]Part{"k": {Placeholder: phKey, Real: realKey, Placement: testPlaces}},
		Scope: []pattern.Spec{spec("plain.test", "/*")},
	}}}, map[string]http.HandlerFunc{
		"plain.test:80": echo,
	})
	resp, _ := e.get("http://plain.test/hello?key="+phKey, "X-Key", phKey)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// Real values only travel encrypted: over plain HTTP to a host that isn't local, the
	// placeholders go as they are (as SwapTransport does).
	r, _ := e.last()
	if r.URL.Query().Get("key") != phKey || r.Header.Get("X-Key") != phKey {
		t.Errorf("swapped over plain HTTP: %s %s", r.URL, r.Header.Get("X-Key"))
	}
	resp, body := e.get("https://nowhere.test/")
	if resp.StatusCode != 502 || !strings.Contains(string(body), "upstream_error") {
		t.Errorf("unreachable: %d %s", resp.StatusCode, body)
	}
	ls := e.lines(2)
	if ls[0].Request.URL != "http://plain.test/hello?key="+phKey || ls[1].Request.Status != 502 {
		t.Errorf("lines: %+v", ls)
	}
	assertNoSecrets(t, e.dir, realKey)

	// To one of the run's own services (Config.LocalHosts), plain HTTP is swapped.
	e = newEnv(t, Config{LocalHosts: []string{"plain.test"}, Credentials: []Credential{{
		Name: "plain", Flow: FlowStatic, Parts: map[string]Part{"k": {Placeholder: phKey, Real: realKey, Placement: testPlaces}},
		Scope: []pattern.Spec{spec("plain.test", "/*")},
	}}}, map[string]http.HandlerFunc{"plain.test:80": echo})
	e.get("http://plain.test/hello?key="+phKey, "X-Key", phKey)
	if r, _ := e.last(); r.URL.Query().Get("key") != realKey || r.Header.Get("X-Key") != realKey {
		t.Errorf("not swapped to a local host: %s %s", r.URL, r.Header.Get("X-Key"))
	}
	assertNoSecrets(t, e.dir, realKey)
}

func TestGzipResponse(t *testing.T) {
	want := strings.Repeat("hello gzip ", 100)
	var gotAE string
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"cdn.test": func(w http.ResponseWriter, r *http.Request) {
			gotAE = r.Header.Get("Accept-Encoding")
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			io.WriteString(gz, want)
			gz.Close()
		},
	})
	resp, body := e.get("https://cdn.test/page", "Accept-Encoding", "br, gzip;q=0.9, zstd, *")
	if gotAE != "gzip;q=0.9" {
		t.Errorf("upstream Accept-Encoding %q", gotAE)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("client should get the gzip bytes, got encoding %q", resp.Header.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != want {
		t.Errorf("client body wrong")
	}
	r := e.lines(1)[0].Request
	if string(r.RespBody) != want {
		t.Errorf("recorded body not decoded: %q", r.RespBody[:min(len(r.RespBody), 20)])
	}
	if r.Header["Accept-Encoding"][0] != "br, gzip;q=0.9, zstd, *" {
		t.Errorf("record should show what the agent sent: %v", r.Header["Accept-Encoding"])
	}
}

// Every Accept-Encoding header is read: an empty first one doesn't let a second one's br or zstd
// through to the upstream.
func TestAcceptEncodingEveryHeader(t *testing.T) {
	var got []string
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"cdn.test": func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Values("Accept-Encoding")
			io.WriteString(w, "ok")
		},
	})
	for _, c := range []struct {
		sent []string
		want string
	}{
		{[]string{"", "br"}, "identity"}, // nothing readable left: identity, never no header (any coding)
		{[]string{"", "zstd, gzip"}, "gzip"},
		{[]string{"gzip", "br, zstd"}, "gzip"},
		{[]string{"identity", "deflate;q=0.5, *"}, "identity, deflate;q=0.5"},
	} {
		req, _ := http.NewRequest("GET", "https://cdn.test/page", nil)
		req.Header["Accept-Encoding"] = c.sent
		if resp, _ := e.do(req); resp.StatusCode != 200 {
			t.Fatalf("%q: %d", c.sent, resp.StatusCode)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%q: upstream Accept-Encoding %q, want %q", c.sent, got, c.want)
		}
	}
}

func TestBodyCap(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 5000)
	e := newEnv(t, Config{MaxBody: 1000}, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) { w.Write(big) },
	})
	_, body := e.post("https://api.vendor.test/up", "application/octet-stream", bytes.Repeat([]byte("y"), 3000))
	if len(body) != 5000 {
		t.Errorf("client got %d bytes", len(body))
	}
	l := e.lines(1)[0]
	if len(l.Request.Body) != 1000 || len(l.Request.RespBody) != 1000 {
		t.Errorf("record bodies %d, %d", len(l.Request.Body), len(l.Request.RespBody))
	}
	if l.Truncated["body"] != 3000 || l.Truncated["resp_body"] != 5000 {
		t.Errorf("truncated %v", l.Truncated)
	}
}

func TestCapNeverLeavesPartOfASecret(t *testing.T) {
	cred := Credential{Name: "hook", Flow: FlowSigning, Parts: map[string]Part{"secret": {Real: realSign}}}
	e := newEnv(t, Config{MaxBody: 100, Credentials: []Credential{cred}}, map[string]http.HandlerFunc{
		"api.vendor.test": echo,
	})
	body := append(bytes.Repeat([]byte("a"), 90), []byte(realSign)...) // the secret straddles byte 100
	e.post("https://api.vendor.test/x", "text/plain", body)
	r := e.lines(1)[0].Request
	if bytes.Contains(r.Body, []byte(realSign[:4])) {
		t.Errorf("cut body keeps the start of a secret: %q", r.Body)
	}
	assertNoSecrets(t, e.dir, realSign)
}

func TestBasicAuthSwap(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			u, p, _ := r.BasicAuth()
			if u != realKey || p != realSecret {
				w.WriteHeader(401)
				return
			}
			// An API that echoes the secret: the record must redact responses too.
			fmt.Fprintf(w, `{"key":%q}`, realKey)
		},
	})
	req, _ := http.NewRequest("GET", "https://api.vendor.test/v1/me", nil)
	req.SetBasicAuth(phKey, phSecret)
	resp, _ := e.do(req)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	r := e.lines(1)[0].Request
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(phKey+":"+phSecret))
	if r.Header["Authorization"][0] != want {
		t.Errorf("recorded Authorization %q", r.Header["Authorization"][0])
	}
	if !strings.Contains(string(r.RespBody), phKey) {
		t.Errorf("response not redacted to the placeholder: %s", r.RespBody)
	}
	if len(r.Using) != 1 || r.Using[0] != "vendor" {
		t.Errorf("using %v", r.Using)
	}
	assertNoSecrets(t, e.dir, realKey, realSecret, realKey+":"+realSecret)
}

func TestBodySwaps(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
		"api.vendor.test":   echo,
		"other.vendor.test": echo,
	})
	check := func(name string, wantReal bool) {
		t.Helper()
		r, b := e.last()
		all := r.URL.String() + fmt.Sprint(r.Header) + string(b)
		if dec, err := url.QueryUnescape(all); err == nil {
			all += dec
		}
		hasReal := strings.Contains(all, realKey) || strings.Contains(all, realSecret)
		hasPh := strings.Contains(all, phKey) || strings.Contains(all, phSecret)
		if hasReal != wantReal || hasPh == wantReal {
			t.Errorf("%s: upstream real=%v placeholder=%v; body %q", name, hasReal, hasPh, b)
		}
	}
	for _, base := range []string{"https://api.vendor.test/v1/x", "https://other.vendor.test/v1/x"} {
		inScope := strings.Contains(base, "api.")
		// Query string.
		e.get(base + "?api_key=" + phKey + "&s=" + url.QueryEscape(phSecret))
		check("query "+base, inScope)
		if inScope {
			r, _ := e.last()
			if r.URL.Query().Get("s") != realSecret {
				t.Errorf("query value %q", r.URL.Query().Get("s"))
			}
		}
		// Form: the declared fields (key, s) swapped, nothing else.
		form := url.Values{"key": {phKey}, "s": {phSecret}, "n": {"1"}}
		e.post(base, "application/x-www-form-urlencoded", []byte(form.Encode()))
		check("form "+base, inScope)
		if inScope {
			_, b := e.last()
			v, _ := url.ParseQuery(string(b))
			if v.Get("key") != realKey || v.Get("s") != realSecret || v.Get("n") != "1" {
				t.Errorf("form %v", v)
			}
		}
		// JSON: a declared top-level field holding exactly the placeholder; a nested one, an
		// undeclared one and a longer value stay placeholders.
		js := fmt.Sprintf(`{"key":%q,"s":%q,"auth":{"key":%q},"note":"Bearer %s"}`, phKey, phSecret, phKey, phSecret)
		e.post(base, "application/json; charset=utf-8", []byte(js))
		_, b := e.last()
		var m struct {
			Key, S, Note string
			Auth         struct{ Key string }
		}
		wantKey, wantS := phKey, phSecret
		if inScope {
			wantKey, wantS = realKey, realSecret
		}
		if err := json.Unmarshal(b, &m); err != nil || m.Key != wantKey || m.S != wantS || m.Auth.Key != phKey || m.Note != "Bearer "+phSecret {
			t.Errorf("json %s %s (%v)", base, b, err)
		}
		// Multipart: text fields swapped, files untouched.
		var mb bytes.Buffer
		mw := multipart.NewWriter(&mb)
		mw.WriteField("api_key", phKey)
		fw, _ := mw.CreateFormFile("file", "notes.txt")
		io.WriteString(fw, "file mentions "+phKey)
		mw.Close()
		e.post(base, mw.FormDataContentType(), mb.Bytes())
		r, b := e.last()
		mr := multipart.NewReader(bytes.NewReader(b), mustBoundary(t, r.Header.Get("Content-Type")))
		f, err := mr.ReadForm(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		wantField := phKey
		if inScope {
			wantField = realKey
		}
		if f.Value["api_key"][0] != wantField {
			t.Errorf("multipart field %q", f.Value["api_key"][0])
		}
		fh, _ := f.File["file"][0].Open()
		fb, _ := io.ReadAll(fh)
		if string(fb) != "file mentions "+phKey {
			t.Errorf("multipart file changed: %q", fb)
		}
	}
	// Outside the path scope on the right host: untouched.
	e.get("https://api.vendor.test/v2/x?api_key=" + phKey)
	check("path out of scope", false)

	for _, l := range e.lines(9) {
		if strings.Contains(l.Request.URL, "other.vendor") || strings.Contains(l.Request.URL, "/v2/") {
			continue
		}
		if !strings.Contains(string(l.Request.Body)+l.Request.URL, phKey) {
			t.Errorf("record lost the placeholder: %s %q", l.Request.URL, l.Request.Body)
		}
	}
	assertNoSecrets(t, e.dir, realKey, realSecret)
}

func mustBoundary(t *testing.T, ct string) string {
	t.Helper()
	_, b, ok := strings.Cut(ct, "boundary=")
	if !ok {
		t.Fatalf("no boundary in %q", ct)
	}
	return strings.Trim(b, `"`)
}

// makeJWT builds an unsigned-looking JWT with a random-ish signature.
func makeJWT(claims map[string]any, sig string) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding.EncodeToString
	return enc(h) + "." + enc(c) + "." + enc([]byte(sig))
}

func ccCred(pass bool) Credential {
	return Credential{
		Name: "acme-sandbox",
		Flow: FlowClientCredentials,
		Parts: map[string]Part{
			"client_key":    {Placeholder: phClient, Real: realClient, Placement: []string{"basic:user", "body:client_id"}},
			"client_secret": {Placeholder: phCSec, Real: realCSec, Placement: []string{"basic:password", "body:client_secret"}},
		},
		Scope:      []pattern.Spec{spec("api.acmeprint.test", "/*")},
		TokenURL:   &pattern.Spec{Host: "auth.acmeprint.test", Path: "/realms/x/token"},
		PassTokens: pass,
	}
}

func TestClientCredentials(t *testing.T) {
	exp := time.Now().Add(time.Hour).Unix()
	realAccess := makeJWT(map[string]any{"exp": exp, "sub": "client-1", "scope": "print"}, "REAL-SIGNATURE-bytes-0123456789abcdef")
	realRefresh := "rt_REALREFRESH8c7d6e5f4a3b2c1d0e9f"
	realAccess2 := "at.REALOPAQUE.99887766554433221100"
	var tokenCalls int
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			tokenCalls++
			r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			switch r.Form.Get("grant_type") {
			case "client_credentials":
				u, p, _ := r.BasicAuth()
				if u != realClient || p != realCSec {
					w.WriteHeader(401)
					io.WriteString(w, `{"error":"invalid_client"}`)
					return
				}
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				fmt.Fprintf(gz, `{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expires_in":3600}`, realAccess, realRefresh)
				gz.Close()
			case "refresh_token":
				if r.Form.Get("refresh_token") != realRefresh {
					w.WriteHeader(400)
					return
				}
				fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, realAccess2)
			}
		},
		"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			a := r.Header.Get("Authorization")
			if a != "Bearer "+realAccess && a != "Bearer "+realAccess2 {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jobs":[]}`)
		},
	})

	// 1. The exchange, with placeholders in Basic auth.
	req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/realms/x/token", strings.NewReader("grant_type=client_credentials"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(phClient, phCSec)
	resp, body := e.do(req)
	if resp.StatusCode != 200 {
		t.Fatalf("token: %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("substituted body should be sent decoded")
	}
	var tok struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Type    string `json:"token_type"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		t.Fatal(err)
	}
	if tok.Access == realAccess || tok.Refresh == realRefresh || tok.Type != "Bearer" {
		t.Fatalf("agent got real tokens")
	}
	// The JWT substitute keeps header and claims.
	ra, sa := strings.Split(realAccess, "."), strings.Split(tok.Access, ".")
	if len(sa) != 3 || sa[0] != ra[0] || sa[1] != ra[1] || sa[2] == ra[2] || len(sa[2]) != len(ra[2]) || !strings.HasPrefix(sa[2], SubMarker) {
		t.Errorf("JWT substitute %q", tok.Access)
	}
	if len(tok.Refresh) != len(realRefresh) || !strings.HasPrefix(tok.Refresh, "rt_"+SubMarker) {
		t.Errorf("opaque substitute %q", tok.Refresh)
	}

	// 2. A scoped API call with the substitute.
	resp, body = e.get("https://api.acmeprint.test/print-jobs/", "Authorization", "Bearer "+tok.Access)
	if resp.StatusCode != 200 {
		t.Fatalf("api: %d %s", resp.StatusCode, body)
	}

	// 3. Refresh with the substitute refresh token in a form body.
	resp, body = e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded",
		[]byte(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.Refresh}}.Encode()))
	if resp.StatusCode != 200 {
		t.Fatalf("refresh: %d", resp.StatusCode)
	}
	var tok2 struct {
		Access string `json:"access_token"`
	}
	json.Unmarshal(body, &tok2)
	if tok2.Access == realAccess2 || len(tok2.Access) != len(realAccess2) || tok2.Access[2] != '.' || tok2.Access[13] != '.' || !strings.Contains(strings.ToLower(tok2.Access), SubMarker) {
		t.Errorf("second substitute %q", tok2.Access)
	}
	resp, _ = e.get("https://api.acmeprint.test/print-jobs/", "Authorization", "Bearer "+tok2.Access)
	if resp.StatusCode != 200 {
		t.Errorf("second token rejected")
	}

	ls := e.lines(4)
	for _, l := range ls {
		if len(l.Request.Using) != 1 || l.Request.Using[0] != "acme-sandbox" {
			t.Errorf("%s using %v", l.Request.URL, l.Request.Using)
		}
	}
	if !strings.Contains(string(ls[0].Request.RespBody), tok.Access) {
		t.Errorf("record should show the substitute the agent got")
	}
	if ls[1].Request.Header["Authorization"][0] != "Bearer "+tok.Access {
		t.Errorf("record Authorization %q", ls[1].Request.Header["Authorization"][0])
	}

	var issued []Issued
	b, _ := os.ReadFile(filepath.Join(e.dir, "issued.json"))
	if err := json.Unmarshal(b, &issued); err != nil || len(issued) != 3 {
		t.Fatalf("issued.json: %s", b)
	}
	if issued[0].Substitute != tok.Access || issued[0].Field != "access_token" || issued[1].Substitute != tok.Refresh || issued[2].Substitute != tok2.Access {
		t.Errorf("issued %+v", issued)
	}
	assertNoSecrets(t, e.dir, realClient, realCSec, realClient+":"+realCSec, realAccess, realRefresh, realAccess2, ra[2])
}

func TestPassTokens(t *testing.T) {
	realAccess := makeJWT(map[string]any{"sub": "c"}, "REALSIGPASS-abcdefabcdef")
	e := newEnv(t, Config{Credentials: []Credential{ccCred(true)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q}`, realAccess)
		},
		"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+realAccess {
				w.WriteHeader(401)
			}
		},
	})
	_, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials&client_id="+phClient))
	var tok struct {
		Access string `json:"access_token"`
	}
	json.Unmarshal(body, &tok)
	if tok.Access != realAccess {
		t.Fatalf("pass_tokens should hand over the real token")
	}
	resp, _ := e.get("https://api.acmeprint.test/x", "Authorization", "Bearer "+tok.Access)
	if resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	}
	ls := e.lines(2)
	var issued []Issued
	b, _ := os.ReadFile(filepath.Join(e.dir, "issued.json"))
	json.Unmarshal(b, &issued)
	if len(issued) != 1 || !issued[0].PassedReal || !strings.Contains(ls[1].Request.Header["Authorization"][0], issued[0].Substitute) {
		t.Errorf("issued %+v, header %v", issued, ls[1].Request.Header["Authorization"])
	}
	assertNoSecrets(t, e.dir, realAccess, strings.Split(realAccess, ".")[2])

	// The real token the agent got is listed, owner-only, for the runner to redact.
	pb, err := os.ReadFile(filepath.Join(e.dir, PassedFile))
	if err != nil {
		t.Fatal(err)
	}
	var passed []Passed
	if err := json.Unmarshal(pb, &passed); err != nil || len(passed) != 1 || passed[0].Real != realAccess ||
		passed[0].Credential != "acme-sandbox" || passed[0].Field != "access_token" {
		t.Fatalf("%s: %d entries, err %v", PassedFile, len(passed), err)
	}
	if st, err := os.Stat(filepath.Join(e.dir, PassedFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%s's mode: %v %v", PassedFile, st.Mode(), err)
	}
}

// Without pass_tokens, the agent never holds a real token, and none is written down.
func TestSubstitutedTokensAreNotListed(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"at_REALTOKEN0123456789abcdef"}`)
		},
	})
	resp, _ := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	e.lines(1)
	if _, err := os.Stat(filepath.Join(e.dir, PassedFile)); !os.IsNotExist(err) {
		t.Fatalf("%s written without pass_tokens: %v", PassedFile, err)
	}
}

// A token too short to redact reliably isn't handed over.
func TestShortTokenFailsClosed(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{ccCred(true)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"abc12"}`)
		},
	})
	resp, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	if resp.StatusCode != 502 || strings.Contains(string(body), "abc12") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

// A token response substitutes the real token however the server escaped it ("\/", "\u0061",
// lowercase percent-escapes, as PHP's json_encode and other encoders do), and the record never
// holds it either.
func TestTokenEscapingsSubstituted(t *testing.T) {
	const real = "at/REALOPAQUE+99887766554433221100"
	for _, c := range []struct{ name, ct, body string }{
		{"json slash", "application/json", `{"access_token":"at\/REALOPAQUE+99887766554433221100","token_type":"Bearer"}`},
		{"json unicode", "application/json", `{"access_token":"\u0061t\/REALOPAQUE\u002b99887766554433221100","token_type":"Bearer"}`},
		{"json echo elsewhere", "application/json", `{"access_token":"at/REALOPAQUE+99887766554433221100","note":{"t":"at\/REALOPAQUE+99887766554433221100"}}`},
		{"form lowercase", "application/x-www-form-urlencoded", `access_token=at%2fREALOPAQUE%2b99887766554433221100&token_type=bearer`},
		{"form plain", "application/x-www-form-urlencoded", `access_token=at%2FREALOPAQUE%2B99887766554433221100&token_type=bearer`},
		{"json plain", "application/json", `{"access_token":"at/REALOPAQUE+99887766554433221100","token_type":"Bearer"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
				"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", c.ct)
					io.WriteString(w, c.body)
				},
			})
			resp, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
			if resp.StatusCode != 200 {
				t.Fatalf("status %d %s", resp.StatusCode, body)
			}
			var tok string
			if strings.HasPrefix(c.ct, "application/json") {
				var m map[string]any
				if err := json.Unmarshal(body, &m); err != nil {
					t.Fatalf("%s: %v", body, err)
				}
				tok, _ = m["access_token"].(string)
			} else {
				v, _ := url.ParseQuery(string(body))
				tok = v.Get("access_token")
			}
			if tok == "" || tok == real || strings.Contains(string(body), "REALOPAQUE") {
				t.Fatalf("the agent got %s", body)
			}
			e.p.Shutdown(t.Context())
			ents, _ := os.ReadDir(e.dir)
			for _, en := range ents {
				b, _ := os.ReadFile(filepath.Join(e.dir, en.Name()))
				if en.Name() != PassedFile && strings.Contains(string(b), "REALOPAQUE") {
					t.Errorf("%s holds the real token", en.Name())
				}
			}
		})
	}
}

// A token response giving a token field twice fails closed: a client may read either value, and
// the one the proxy didn't read could be another real token.
func TestDuplicateTokenFieldsFailClosed(t *testing.T) {
	for _, c := range []struct{ ct, body string }{
		{"application/json", `{"access_token":"\u0052EALFIRST0123456789abcdef","access_token":"REALSECOND0123456789abcdef"}`},
		{"application/x-www-form-urlencoded", "access_token=REALFIRST0123456789abcdef&access_token=REALSECOND0123456789abcdef"},
	} {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
			"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.ct)
				io.WriteString(w, c.body)
			},
		})
		resp, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
		if resp.StatusCode != 502 || strings.Contains(string(body), "EALFIRST") || strings.Contains(string(body), "REALSECOND") {
			t.Errorf("%s: %d %s", c.ct, resp.StatusCode, body)
		}
	}
}

// A real token still readable after substitution (a field the proxy doesn't rewrite, spelled
// in a way no replacement catches: a form's "%52" for "R") fails closed. A JSON response's every
// string is decoded before substitution, so there no spelling escapes it
// (TestCanonicalJSONTokenResponses).
func TestTokenStillReadableFailsClosed(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			io.WriteString(w, `access_token=REALOPAQUE99887766554433221100&echo=%52EALOPAQUE99887766554433221100`)
		},
	})
	resp, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	if resp.StatusCode != 502 || strings.Contains(string(body), "EALOPAQUE") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

func TestTokenSubstitutionFailsClosed(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "br")
			io.WriteString(w, "not really brotli REALTOKEN")
		},
	})
	resp, body := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	if resp.StatusCode != 502 || strings.Contains(string(body), "REALTOKEN") {
		t.Errorf("got %d %s", resp.StatusCode, body)
	}
}

func TestGuards(t *testing.T) {
	cfg := Config{Guards: []Guard{
		{Name: "production API", Method: "*", To: []pattern.Spec{spec("api.acmeprint.test", "/*", spec("api.acmeprint.test", "/api-docs/*"))}},
		{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("*.sandbox.test", "/*")}},
	}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.acmeprint.test":    echo,
		"api.acme.sandbox.test": echo,
	})
	resp, body := e.post("https://api.acmeprint.test/print-jobs/", "application/json", []byte(`{"a":1}`))
	want := rec.ForbiddenBody
	if resp.StatusCode != 403 || string(body) != want {
		t.Errorf("blocked: %d %s", resp.StatusCode, body)
	}
	if e.upstreamCount() != 0 {
		t.Fatal("a blocked request reached the upstream")
	}
	if resp, _ := e.get("https://api.acmeprint.test/api-docs/openapi.json"); resp.StatusCode != 200 {
		t.Errorf("except path blocked: %d", resp.StatusCode)
	}
	if resp, _ := e.get("https://api.acme.sandbox.test/jobs/1"); resp.StatusCode != 200 {
		t.Errorf("GET blocked by the DELETE guard")
	}
	req, _ := http.NewRequest("DELETE", "https://api.acme.sandbox.test/jobs/1", nil)
	if resp, _ := e.do(req); resp.StatusCode != 403 {
		t.Errorf("DELETE not blocked: %d", resp.StatusCode)
	}
	if e.upstreamCount() != 2 {
		t.Errorf("upstream saw %d requests, want 2", e.upstreamCount())
	}
	ls := e.lines(4)
	if stop(ls[0].Request) != "production API" || string(ls[0].Request.Body) != `{"a":1}` || ls[0].Request.Status != 403 || string(ls[0].Request.RespBody) != want {
		t.Errorf("blocked line %+v", ls[0].Request)
	}
	if stop(ls[1].Request) != "" || stop(ls[3].Request) != "no deletes" {
		t.Errorf("lines %+v", ls)
	}
}

func TestHarnessPassThrough(t *testing.T) {
	cfg := Config{
		HarnessHosts: []string{"api.anthropic.test", "*.sentry.test"},
		Credentials: []Credential{{
			Name: "harness", Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.anthropic.test", "/*")},
		}},
		Harness: callsTo("api.anthropic.test", "/v1/messages"),
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.anthropic.test": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Api-Key") != realHKey {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"type\":\"message_start\"}\n\n")
		},
		"o1.sentry.test": echo,
	})
	resp, body := e.post("https://api.anthropic.test/v1/messages", "application/json", []byte(`{"model":"m","messages":[]}`), "X-Api-Key", phHKey)
	if resp.StatusCode != 200 || !strings.Contains(string(body), "message_start") {
		t.Fatalf("harness: %d %s", resp.StatusCode, body)
	}
	e.post("https://o1.sentry.test/api/1/envelope/", "application/json", []byte(`{}`))
	ls := e.lines(2)
	for _, l := range ls {
		r := l.Request
		if !r.Harness || r.Body != nil || r.RespBody != nil || r.Status != 200 {
			t.Errorf("harness line %+v", r)
		}
	}
	if ls[0].Request.Header["X-Api-Key"][0] != phHKey || ls[0].Request.Using[0] != "harness" {
		t.Errorf("harness header %v using %v", ls[0].Request.Header, ls[0].Request.Using)
	}
	assertNoSecrets(t, e.dir, realHKey)
}

func TestSigningRedactedOnly(t *testing.T) {
	cfg := Config{Credentials: []Credential{{
		Name: "webhook", Flow: FlowSigning,
		Parts: map[string]Part{"secret": {Real: realSign}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/*")},
	}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"secret":%q}`, r.Header.Get("X-Secret"))
		},
	})
	e.get("https://api.vendor.test/x?s="+url.QueryEscape(realSign), "X-Secret", realSign)
	r, _ := e.last()
	if r.Header.Get("X-Secret") != realSign {
		t.Errorf("signing value must pass unchanged")
	}
	l := e.lines(1)[0].Request
	label := redactedLabel("webhook", "secret")
	if l.Header["X-Secret"][0] != label || !strings.Contains(string(l.RespBody), label) || !strings.Contains(l.URL, label) {
		t.Errorf("not redacted: %+v", l)
	}
	if len(l.Using) != 1 || l.Using[0] != "webhook" {
		t.Errorf("using %v", l.Using)
	}
	assertNoSecrets(t, e.dir, realSign)
}

// A WebSocket's frames pass both ways; bytes from the server that aren't frames end the socket
// (the agent gets a close frame, 1002), since the shield can't read them.
func TestWebSocketPassThrough(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"ws.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") != "websocket" {
				w.WriteHeader(400)
				return
			}
			c, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			brw.Flush()
			_, msg, _ := readWSMessage(brw.Reader)
			brw.Write(wsFrame(true, 0x1, append([]byte("echo "), msg...), false))
			brw.WriteString("not a frame\n")
			brw.Flush()
		},
	})
	req, _ := http.NewRequest("GET", "https://ws.vendor.test/socket", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	rw := resp.Body.(io.ReadWriteCloser)
	rw.Write(wsFrame(true, 0x1, []byte("ping"), true))
	br := bufio.NewReader(rw)
	_, got, _ := readWSMessage(br)
	rest, code := wsAll(br)
	rw.Close()
	if string(got) != "echo ping" || code != wsCloseProtocol || len(rest) != 2 {
		t.Errorf("got %q, then %q (close %d)", got, rest, code)
	}
	l := e.lines(1)[0].Request
	if l.Status != 101 || l.URL != "https://ws.vendor.test/socket" || l.RespBody != nil {
		t.Errorf("ws line %+v", l)
	}
}

// TestNoRealValueAnywhere runs every flow, then scans the whole record for every real value.
func TestNoRealValueAnywhere(t *testing.T) {
	realAccess := makeJWT(map[string]any{"exp": 1}, "REAL-SIG-ANYWHERE-0011223344")
	signing := Credential{Name: "sig", Flow: FlowSigning, Parts: map[string]Part{"s": {Placeholder: "ph_sig_0000000000", Real: realSign}}, Scope: []pattern.Spec{spec("api.vendor.test", "/*")}}
	cfg := Config{
		HarnessHosts: []string{"api.anthropic.test"},
		Credentials: []Credential{staticCred(), ccCred(false), signing, {
			Name: "harness", Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.anthropic.test", "/*")},
		}},
		Harness: callsTo("api.anthropic.test", "/v1/messages"),
	}
	reflect := func(w http.ResponseWriter, r *http.Request) {
		// Reflects everything it got, real values included, in headers and body.
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo-Auth", r.Header.Get("Authorization"))
		w.Header().Set("X-Echo-Query", r.URL.RawQuery)
		fmt.Fprintf(w, "%s\n%s\n%s", r.URL.RawQuery, r.Header.Get("Authorization"), b)
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": reflect,
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"REALREFRESH-anywhere-00112233"}`, realAccess)
		},
		"api.acmeprint.test": reflect,
		"api.anthropic.test": reflect,
	})
	e.get("https://api.vendor.test/v1/a?k="+phKey+"&raw="+url.QueryEscape(realSign), "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(phKey+":"+phSecret)))
	e.post("https://api.vendor.test/v1/b", "application/json", []byte(fmt.Sprintf(`{"k":%q,"s":%q,"sig":%q}`, phKey, phSecret, realSign)))
	e.post("https://api.vendor.test/v1/c", "application/x-www-form-urlencoded", []byte("k="+phKey+"&s="+url.QueryEscape(phSecret)))
	req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/realms/x/token", strings.NewReader("grant_type=client_credentials"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(phClient, phCSec)
	_, body := e.do(req)
	var tok struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	json.Unmarshal(body, &tok)
	e.get("https://api.acmeprint.test/x?refresh="+tok.Refresh, "Authorization", "Bearer "+tok.Access)
	e.post("https://api.anthropic.test/v1/messages", "application/json", []byte(`{}`), "X-Api-Key", phHKey)
	e.lines(6)
	assertNoSecrets(t, e.dir, realKey, realSecret, realClient, realCSec, realSign, realHKey, realAccess,
		strings.Split(realAccess, ".")[2], "REALREFRESH-anywhere-00112233", realKey+":"+realSecret, realClient+":"+realCSec)
	raw, _ := os.ReadFile(filepath.Join(e.dir, "requests.jsonl"))
	if bytes.Contains(raw, []byte("REAL")) {
		t.Errorf("requests.jsonl contains REAL")
	}
}

func TestShutdownFlushes(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	e.get("https://api.vendor.test/1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.p.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(readLines(t, e.dir)); n != 1 {
		t.Errorf("%d lines after shutdown", n)
	}
}

func TestUnresolvableHostFailsAtConnect(t *testing.T) {
	out := t.TempDir()
	p, err := New(Config{OutDir: out})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	defer p.Shutdown(context.Background())

	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// .invalid never resolves (RFC 2606).
	fmt.Fprintf(c, "CONNECT no-such-host.invalid:443 HTTP/1.1\r\nHost: no-such-host.invalid:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadGateway || resp.Status != connectNoHostLine {
		t.Fatalf("got %q, want a 502 saying the name didn't resolve", resp.Status)
	}
	if strings.Contains(strings.ToLower(resp.Status), "sax") {
		t.Fatalf("the status names the proxy: %q", resp.Status)
	}
}

func TestUpstreamMessage(t *testing.T) {
	// A name that doesn't resolve and a name the egress filter refused every address of give one
	// message, a failed lookup's, so the agent can't tell which names resolve to an address it may
	// not reach; a refused IP address and a dial that failed are "could not connect"; a timeout
	// keeps its own.
	msg := upstreamMessage("api.example.com", &net.DNSError{Err: "no such host", Name: "api.example.com", IsNotFound: true})
	refused := upstreamMessage("api.example.com", &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("10.0.0.1: %w", errDialRefused)})
	if msg != "could not resolve host: api.example.com" || refused != msg {
		t.Fatalf("got %q and %q", msg, refused)
	}
	if got := upstreamMessage("10.0.0.1:443", &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("10.0.0.1: %w", errDialRefused)}); got != "could not connect to 10.0.0.1:443" {
		t.Fatalf("a refused address: %q", got)
	}
	if got := upstreamMessage("api.example.com", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}); got != "could not connect to api.example.com" {
		t.Fatalf("a refused connection: %q", got)
	}
	if got := upstreamMessage("api.example.com", context.DeadlineExceeded); got != "timed out connecting to api.example.com" {
		t.Fatalf("a timeout: %q", got)
	}
}

// Asked directly, as an origin, the proxy answers like any web server: no sax, no proxy.
func TestOriginRequestIsUnbranded(t *testing.T) {
	e := newEnv(t, Config{}, nil)
	resp, err := http.Get(e.proxy.String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	low := strings.ToLower(string(b))
	if resp.StatusCode != http.StatusNotFound || strings.Contains(low, "sax") || strings.Contains(low, "proxy") {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			if strings.Contains(strings.ToLower(k+v), "sax") {
				t.Fatalf("header %s: %s", k, v)
			}
		}
	}
}

// A request is in requests.jsonl by the time its client has the whole response, however the
// response came (live with a length or streamed, the harness's, an overlay, the proxy's own
// refusal), even when writing the line is slow: the runner reads the record as soon as a turn
// ends, so the turn's last request was missing from it whenever the line came late (a Linux CI
// runner lost an agent's last request this way).
func TestLineWrittenBeforeClientHasResponse(t *testing.T) {
	beforeLine = func() { time.Sleep(100 * time.Millisecond) }
	t.Cleanup(func() { beforeLine = nil })
	pages := t.TempDir()
	big := strings.Repeat("overlay page ", 20000)
	if err := os.WriteFile(filepath.Join(pages, "page.md"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := viaJSON(t, Config{
		HarnessHosts: []string{"harness.test"},
		Guards:       []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test", "/*")}}},
		Replay:       &Replay{Pages: []PageOverlay{{Prefix: "https://docs.vendor.test/guide/", Dir: pages}}},
	})
	body := strings.Repeat("x", 50000)
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/small" {
				w.Write([]byte("small"))
				return
			}
			if r.URL.Path == "/stream" {
				w.Write([]byte("part one "))
				w.(http.Flusher).Flush()
				w.Write([]byte("part two"))
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.Write([]byte(body))
		},
		"harness.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "2")
			w.Write([]byte("ok"))
		},
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("live")) },
	})
	for i, c := range []struct {
		method, url string
		headersOnly bool // the client stops at the headers, closing the body unread
	}{
		{"GET", "https://api.vendor.test/sized", false},
		{"GET", "https://api.vendor.test/small", true},
		{"GET", "https://api.vendor.test/stream", false},
		{"HEAD", "https://api.vendor.test/sized", false},
		{"POST", "https://harness.test/v1/messages", false},
		{"GET", "https://docs.vendor.test/guide/page", false},
		{"DELETE", "https://api.vendor.test/things/1", false},
	} {
		req, _ := http.NewRequest(c.method, c.url, nil)
		if c.headersOnly {
			resp, err := e.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		} else {
			e.do(req)
		}
		lines := readLines(t, e.dir) // no waiting: the line must be there already
		if len(lines) != i+1 || lines[i].Request.Method != c.method || lines[i].Request.URL != c.url {
			var got []string
			for _, l := range lines {
				got = append(got, l.Request.Method+" "+l.Request.URL)
			}
			t.Fatalf("after %s %s the record has %q", c.method, c.url, got)
		}
	}
}

// A line requests.jsonl couldn't take is never lost silently: RecordErrorFile says how many and
// why, and every later request is refused before it leaves, so nothing more goes unrecorded.
func TestRecordFailureIsSticky(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": echo})
	if resp, _ := e.get("https://api.free.test/one"); resp.StatusCode != 200 {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	e.lines(1)
	if _, err := os.Stat(filepath.Join(e.dir, RecordErrorFile)); !os.IsNotExist(err) {
		t.Fatalf("a marker with nothing lost: %v", err)
	}
	e.p.rec.f.Close() // the disk goes away under the proxy
	if resp, _ := e.get("https://api.free.test/two"); resp.StatusCode != 200 {
		t.Fatalf("second: %d", resp.StatusCode)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, RecordErrorFile))
	var re RecordError
	if err != nil || json.Unmarshal(b, &re) != nil || re.Lost != 1 || re.Error == "" {
		t.Fatalf("marker %s: %v", b, err)
	}
	before := e.upstreamCount()
	resp, body := e.get("https://api.free.test/three")
	if resp.StatusCode != 502 || e.upstreamCount() != before || strings.Contains(strings.ToLower(string(body)), "proxy") {
		t.Errorf("after a lost line: %d %s, upstream %d→%d", resp.StatusCode, body, before, e.upstreamCount())
	}
}

// A request whose recording panics (a bug in redacting it) is never lost silently: the line counts
// as lost, as a failed write does, and the proxy goes on.
func TestRecordingPanicCountsALostLine(t *testing.T) {
	beforeLine = func() { var s []int; _ = s[len(s)+1] }
	t.Cleanup(func() { beforeLine = nil })
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": echo})
	e.get("https://api.free.test/one")
	b, err := os.ReadFile(filepath.Join(e.dir, RecordErrorFile))
	if err != nil || !strings.Contains(string(b), `"lost":1`) || !strings.Contains(string(b), "recording the request failed: runtime error") {
		t.Fatalf("record error: %s %v", b, err)
	}
}
