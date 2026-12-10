package proxy

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A config error past syntax names the field and the type, never the value.
func TestParseConfigErrorsQuoteNoValue(t *testing.T) {
	const secretish = "98765432109876543210987"
	_, err := ParseConfig([]byte(`{"out_dir":"/tmp/x","max_body":` + secretish + `}`))
	if err == nil || strings.Contains(err.Error(), secretish) {
		t.Fatalf("got %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "proxy.json")
	os.WriteFile(path, []byte(`{"max_body":`+secretish+`}`), 0o600)
	if _, err := LoadConfig(path); err == nil || strings.Contains(err.Error(), secretish) {
		t.Fatalf("LoadConfig: %v", err)
	}
}

// writeAtomic leaves no temporary file behind when it fails, since one can hold real values.
func TestWriteAtomicCleansUp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, PassedFile)
	if err := os.Mkdir(target, 0o700); err != nil { // a directory in the way: the rename fails
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(target, "x"), nil, 0o600)
	if err := writeAtomic(target, []byte("REALVALUE-0123456789"), 0o600); err == nil {
		t.Fatal("the rename over a directory should fail")
	}
	if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("the temporary file is left: %v", err)
	}
}

// The record's files are the owner's alone.
func TestRecordFilesOwnerOnly(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	e.get("https://free.test/")
	e.lines(1)
	for _, name := range []string{"requests.jsonl", "issued.json"} {
		fi, err := os.Stat(filepath.Join(e.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", name, fi.Mode().Perm())
		}
	}
}

// The request goes upstream as the record has it: Forwarded and X-Forwarded-* headers and a
// query pair Go can't parse aren't dropped.
func TestForwardedHeadersAndRawQueryKept(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	e.do(rawReq("GET", "https", "free.test", "/x?a=1&b=%zz&c=3", nil))
	req, _ := e.last()
	if req.URL.RawQuery != "a=1&b=%zz&c=3" {
		t.Errorf("query %q", req.URL.RawQuery)
	}
	r2, _ := http.NewRequest("GET", "https://free.test/y", nil)
	r2.Header.Set("X-Forwarded-For", "203.0.113.9")
	r2.Header.Set("Forwarded", "for=203.0.113.9")
	e.do(r2)
	req, _ = e.last()
	if req.Header.Get("X-Forwarded-For") != "203.0.113.9" || req.Header.Get("Forwarded") != "for=203.0.113.9" {
		t.Errorf("headers %v", req.Header)
	}
}

// Request bodies held at once count against one budget: past it a request is refused with a
// 503, and what each held is given back when it ends.
func TestRequestBodiesShareABudget(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	e.p.headBudget = 1000
	if resp, _ := e.post("https://free.test/x", "text/plain", []byte(strings.Repeat("a", 2000))); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("past the budget: %d, want 503", resp.StatusCode)
	}
	for range 3 {
		if resp, _ := e.post("https://free.test/x", "text/plain", []byte(strings.Repeat("a", 600))); resp.StatusCode != 200 {
			t.Errorf("within the budget: %d", resp.StatusCode)
		}
	}
	// The handler gives its bytes back as it returns, which may be just after the client has
	// the response.
	for i := 0; e.p.heldBytes.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := e.p.heldBytes.Load(); n != 0 {
		t.Errorf("%d bytes still held", n)
	}
}

// Two bodies held at once share the budget: while one waits on its server, a second that would
// take the total past it is refused, and once the first ends the next fits again.
func TestRequestBodiesShareABudgetConcurrently(t *testing.T) {
	release, arrived := make(chan struct{}), make(chan struct{}, 1)
	slow := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			arrived <- struct{}{}
			<-release
		}
		echo(w, r)
	}
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": slow})
	e.p.headBudget = 1000
	first := make(chan int, 1)
	go func() {
		resp, _ := e.post("https://free.test/slow", "text/plain", []byte(strings.Repeat("a", 600)))
		first <- resp.StatusCode
	}()
	<-arrived
	if n := e.p.heldBytes.Load(); n < 600 {
		t.Fatalf("the first body isn't held while its server works: %d bytes", n)
	}
	if resp, _ := e.post("https://free.test/x", "text/plain", []byte(strings.Repeat("b", 600))); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a second body past the shared budget: %d, want 503", resp.StatusCode)
	}
	close(release)
	if code := <-first; code != 200 {
		t.Errorf("the first: %d", code)
	}
	for i := 0; e.p.heldBytes.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if resp, _ := e.post("https://free.test/x", "text/plain", []byte(strings.Repeat("c", 600))); resp.StatusCode != 200 {
		t.Errorf("after the first ended: %d", resp.StatusCode)
	}
}
