package crawl

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The client's own transport: no proxy, HTTP/1.1 only, TLS 1.2 or later.
func TestServiceTransport(t *testing.T) {
	tr := serviceTransport(nil)
	if tr.Proxy != nil || tr.TLSNextProto == nil || len(tr.TLSNextProto) != 0 || tr.ForceAttemptHTTP2 ||
		tr.TLSClientConfig.MinVersion != tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("transport: %+v", tr)
	}
}

// A key is read only through its reference and refused, unechoed, when unset, short or not printable
// ASCII; it prints and marshals as [redacted].
func TestCrawlerKeyRefusals(t *testing.T) {
	good := "fc-" + strings.Repeat("a1", 12)
	for name, v := range map[string]string{
		"unset":     "",
		"short":     "fc-1234",
		"a space":   "fc-abc def-123456",
		"a newline": good[:10] + "\n" + good[10:], // an edge newline is trimmed, as every resolved value is
		"control":   "fc-abc\x7fdef123456",
		"non-ASCII": "fc-abcdéf123456",
	} {
		t.Setenv("TEST_CRAWL_KEY", v)
		_, err := ResolveKey(context.Background(), "", "TEST_CRAWL_KEY")
		if err == nil || v != "" && strings.Contains(err.Error(), strings.TrimSpace(v)) || !strings.Contains(err.Error(), "the variable TEST_CRAWL_KEY") {
			t.Errorf("%s: %v", name, err)
		}
	}
	t.Setenv("TEST_CRAWL_KEY", good)
	k, err := ResolveKey(context.Background(), "", "TEST_CRAWL_KEY")
	if err != nil || string(k) != good {
		t.Fatalf("a good key: %v", err)
	}
	b, _ := json.Marshal(struct{ K Key }{k})
	if s := fmt.Sprint(k) + fmt.Sprintf("%v %s %q %#v %x", k, k, k, k, k) + string(b); strings.Contains(s, good) || strings.Contains(s, "61") {
		t.Errorf("the key printed: %s", s)
	}
	f := filepath.Join(t.TempDir(), "key")
	os.WriteFile(f, []byte(good+"\n"), 0o600)
	if k, err := ResolveKey(context.Background(), "file://"+f, "TEST_CRAWL_KEY"); err != nil || string(k) != good {
		t.Errorf("a file key with its newline: %v", err)
	}
	if _, err := ResolveKey(context.Background(), good, "TEST_CRAWL_KEY"); err == nil || strings.Contains(err.Error(), good) {
		t.Errorf("a pasted key as the reference: %v", err)
	}
}

// cutBody returns some bytes, then a read error: an answer cut short.
type cutBody struct{ sent bool }

func (b *cutBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, `{"error":"Unauth`), nil
	}
	return 0, errors.New("connection reset")
}
func (b *cutBody) Close() error { return nil }

type cutTransport struct{ status int }

func (t cutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: t.status, Header: http.Header{}, Body: &cutBody{}, Request: r}, nil
}

// A refused key is refused even when its error body is cut short: no job was made, so it's charged
// nothing, never read as an unknown outcome.
func TestServiceRefusalWithACutBody(t *testing.T) {
	for _, status := range []int{401, 403} {
		c := NewServiceClient("https://crawl.example", Key("fc-"+strings.Repeat("a1", 12)), ClientOptions{Transport: cutTransport{status}})
		got, _, err := c.Do(context.Background(), http.MethodPost, "/v2/crawl", "/v2/crawl", nil, map[string]int{"a": 1}, &struct{}{})
		if got != status || !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%d with a cut body: %d, %v", status, got, err)
		}
	}
	c := NewServiceClient("https://crawl.example", Key("fc-"+strings.Repeat("a1", 12)), ClientOptions{Transport: cutTransport{200}})
	if _, _, err := c.Do(context.Background(), http.MethodGet, "/v2/crawl/{id}", "/v2/crawl/x", nil, nil, &struct{}{}); err == nil || errors.Is(err, ErrUnauthorized) {
		t.Errorf("200 with a cut body: %v", err)
	}
}
