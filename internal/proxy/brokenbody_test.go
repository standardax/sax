package proxy

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A body of known length that breaks off partway, from a host no credential names, still goes
// through the redaction: an echo of a real value in what arrived reaches the agent as its
// placeholder, never raw, and the break reaches the agent as an error.
func TestKnownLengthReadErrorStillRedacted(t *testing.T) {
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", "400000")
		// More than the agent-side writer buffers, so what arrived is passed on before the break.
		io.WriteString(w, "your key is "+realKey+" and more "+strings.Repeat(".", 64<<10))
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler) // the connection breaks before the declared length
	})
	req, _ := http.NewRequest("GET", "https://docs.other.test/debug", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("no response: %v", err)
	}
	defer resp.Body.Close()
	got, rerr := io.ReadAll(resp.Body)
	if strings.Contains(string(got), realKey) || strings.Contains(string(got), realKey[:8]) {
		t.Errorf("the agent got the real value: %q", got)
	}
	if rerr == nil && len(got) == 400000 {
		t.Errorf("a broken body read as whole")
	}
}

// An encoded body whose source breaks off after its encoding's end (a deflate stream complete, the
// declared length not) reaches the agent with the source's error, not a clean end, on every read.
func TestDecodedEndKeepsTheSourceError(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{})
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	io.WriteString(zw, "hello")
	zw.Close()
	broke := errors.New("the connection broke")
	resp := &http.Response{Header: http.Header{"Content-Encoding": {"deflate"}},
		Body: io.NopCloser(io.MultiReader(bytes.NewReader(buf.Bytes()), &errReader{err: broke}))}
	if err := e.p.streamShielded(resp, "deflate", nil, false, func(s string) error { return errors.New(s) }); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	if string(got) != "hello" || !errors.Is(err, broke) {
		t.Errorf("read %q, %v; want hello and the source's error", got, err)
	}
	if _, err := resp.Body.Read(make([]byte, 8)); !errors.Is(err, broke) {
		t.Errorf("a read after the error: %v", err)
	}
}
