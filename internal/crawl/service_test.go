package crawl

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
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
		"a newline": good + "\n",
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
