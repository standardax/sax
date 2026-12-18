package proxy

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// pipelineEnv is a proxy with an exercise whose upstream holds /slow until released.
func pipelineEnv(t *testing.T) (e *sideEnv, write func(HostSpend), release func()) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write = func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	held := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	t.Cleanup(release)
	e = newSideEnv(t, Config{HostSpendFile: host, HasExercise: true}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-held
		}
		io.WriteString(w, "ok")
	})
	return e, write, release
}

// waitSeen waits until the upstream got a request for path.
func (e *sideEnv) waitSeen(path string) {
	e.t.Helper()
	for i := 0; i < 500; i++ {
		e.mu.Lock()
		for _, r := range e.seen {
			if r.URL.Path == path {
				e.mu.Unlock()
				return
			}
		}
		e.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("the upstream never got %s", path)
}

// pipelined sends two requests at once on c (accepted during startup): the first held upstream
// until the phase moves to a request's, then released; it reads what answers come.
func pipelined(t *testing.T, e *sideEnv, c net.Conn, write func(HostSpend), release func(), first, second string) {
	t.Helper()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, first+second); err != nil {
		t.Fatal(err)
	}
	e.waitSeen("/slow")
	write(HostSpend{Exercise: "request:portal"})
	time.Sleep(50 * time.Millisecond)
	release()
	br := bufio.NewReader(c)
	for i := 0; i < 2; i++ {
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			break // the proxy closed the connection: the second request wasn't served
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// noLaterPhase fails when a request queued before the phase changed was stamped with the later
// phase.
func noLaterPhase(t *testing.T, e *sideEnv) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	for _, l := range readLines(t, e.dir) {
		if strings.HasSuffix(l.Request.URL, "/v1/me") && l.Request.Phase == "request:portal" {
			t.Errorf("a request sent during startup, pipelined behind a slow one, was stamped %q: %+v", l.Request.Phase, l.Request)
		}
	}
}

// A request pipelined on a connection accepted during startup, sent before the phase moved to a
// request's, is never stamped with that request's phase: on the explicit proxy's plain HTTP
// .
func TestExercisePipelinedExplicit(t *testing.T) {
	e, write, release := pipelineEnv(t)
	write(HostSpend{Exercise: "startup"})
	hostHdr := "api.vendor.test:" + strconv.Itoa(e.plainPort)
	c, err := net.Dial("tcp", e.explicit)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pipelined(t, e, c, write, release,
		"GET http://"+hostHdr+"/slow HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n",
		"GET http://"+hostHdr+"/v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")
	noLaterPhase(t, e)
}

// The same inside a CONNECT tunnel opened during startup.
func TestExercisePipelinedTunnel(t *testing.T) {
	e, write, release := pipelineEnv(t)
	write(HostSpend{Exercise: "startup"})
	ipHost := "127.0.0.1:" + strconv.Itoa(e.tlsPort)
	raw, err := net.Dial("tcp", e.explicit)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(raw, "CONNECT "+ipHost+" HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n")
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	c := tls.Client(&bufConn{Conn: raw, r: br}, &tls.Config{ServerName: "127.0.0.1", RootCAs: e.pool, InsecureSkipVerify: true})
	pipelined(t, e, c, write, release,
		"GET /slow HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n",
		"GET /v1/me HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n")
	noLaterPhase(t, e)
}

// The same on a transparent connection accepted during startup.
func TestExercisePipelinedTransparent(t *testing.T) {
	e, write, release := pipelineEnv(t)
	write(HostSpend{Exercise: "startup"})
	hostHdr := "api.vendor.test:" + strconv.Itoa(e.plainPort)
	c, err := net.Dial("tcp", e.addr(e.plainPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pipelined(t, e, c, write, release,
		"GET /slow HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n",
		"GET /v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")
	noLaterPhase(t, e)
}

// bufConn reads what a bufio.Reader already took from the connection first.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }
