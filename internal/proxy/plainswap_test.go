package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// seenSwap is what an upstream got of the three places the proxy swaps: a header, the query and
// a JSON body.
type seenSwap struct{ header, query, body string }

func (s seenSwap) holds(v string) bool {
	return strings.Contains(s.header, v) || strings.Contains(s.query, v) || strings.Contains(s.body, v)
}

// A credential scoped to "api.vendor.test:443", or to the host with no port, is never swapped into
// a plain-HTTP request to that host (a pattern's :443 also matches a request with no port, and
// normHost drops :80 from a plain one): through the explicit proxy and the transparent :80
// listener alike, the upstream gets the placeholders in the header, the query and the body. The
// same request over HTTPS gets the real values.
func TestNoRealValueOverPlainHTTP(t *testing.T) {
	for _, scope := range []string{"api.vendor.test:443", "api.vendor.test"} {
		t.Run(scope, func(t *testing.T) {
			cred := staticCred()
			cred.Scope = []pattern.Spec{{Host: scope, Path: "/*"}}
			cfg := Config{Credentials: []Credential{cred}}
			var mu sync.Mutex
			var got []seenSwap
			h := func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				got = append(got, seenSwap{r.Header.Get("Authorization"), r.URL.RawQuery, string(b)})
				mu.Unlock()
				io.WriteString(w, "ok")
			}
			last := func() seenSwap {
				mu.Lock()
				defer mu.Unlock()
				if len(got) == 0 {
					t.Fatal("no upstream request")
				}
				return got[len(got)-1]
			}
			query := "k=" + url.QueryEscape(phKey)
			body := `{"s":"` + phSecret + `"}`
			check := func(how string, s seenSwap, tls bool) {
				t.Helper()
				for _, real := range []string{realKey, realSecret} {
					if !tls && s.holds(real) {
						t.Errorf("%s: a real value over plain HTTP: %+v", how, s)
					}
				}
				if tls {
					if s.header != "Bearer "+realKey || !strings.Contains(s.query, url.QueryEscape(realKey)) || !strings.Contains(s.body, "REALSECRET") {
						t.Errorf("%s: not swapped over HTTPS: %+v", how, s)
					}
				} else if s.header != "Bearer "+phKey || !strings.Contains(s.query, phKey) || !strings.Contains(s.body, phSecret) {
					t.Errorf("%s: the placeholders didn't reach the upstream: %+v", how, s)
				}
			}

			// The explicit proxy: plain HTTP, then HTTPS, to the same host.
			e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test:80": h, "api.vendor.test": h})
			for _, u := range []string{"http://api.vendor.test/v1/x?", "http://api.vendor.test:80/v1/x?", "https://api.vendor.test/v1/x?", "https://api.vendor.test:443/v1/x?"} {
				e.post(u+query, "application/json", []byte(body), "Authorization", "Bearer "+phKey)
				check("explicit "+u, last(), strings.HasPrefix(u, "https"))
			}

			// The transparent side: dialed as port 80 (plain) and 443 (TLS).
			se := newSideEnv(t, cfg, h)
			plainUp, tlsUp := "127.0.0.1:"+strconv.Itoa(se.plainPort), "127.0.0.1:"+strconv.Itoa(se.tlsPort)
			tr := se.p.Transport.(*http.Transport)
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch {
				case strings.HasSuffix(addr, ":80"):
					addr = plainUp
				case strings.HasSuffix(addr, ":443"):
					addr = tlsUp
				default:
					return nil, fmt.Errorf("no test upstream for %s", addr)
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}
			raw := func(hostHdr string) string {
				return "POST /v1/x?" + query + " HTTP/1.1\r\nHost: " + hostHdr + "\r\nAuthorization: Bearer " + phKey +
					"\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n" + body
			}
			if resp, b, err := se.plainDo(80, raw("api.vendor.test")); err != nil || resp.StatusCode != 200 {
				t.Fatalf("transparent :80: %v %v %q", resp, err, b)
			}
			check("transparent :80", last(), false)
			if resp, b, err := se.tlsDo(443, "api.vendor.test", raw("api.vendor.test")); err != nil || resp.StatusCode != 200 {
				t.Fatalf("transparent :443: %v %v %q", resp, err, b)
			}
			check("transparent :443", last(), true)
			if bytes.Contains(readAll(t, se.dir), []byte(realKey)) {
				t.Error("a real value in the record")
			}
		})
	}
}

func readAll(t *testing.T, dir string) []byte {
	t.Helper()
	var b []byte
	for _, l := range readLines(t, dir) {
		b = append(b, fmt.Sprintf("%+v", l)...)
	}
	return b
}
