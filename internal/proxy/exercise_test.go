package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// exerciseEnv is a proxy with an exercise (Config.HasExercise) and the host's file it reads.
func exerciseEnv(t *testing.T, has bool) (*testEnv, func(HostSpend), string) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, HostSpendFile: host, HasExercise: has})
	return newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo}), write, host
}

func stamps(t *testing.T, ls []Line, want [][2]string) {
	t.Helper()
	for i, l := range ls {
		if got := [2]string{l.Request.Source, l.Request.Phase}; i < len(want) && got != want[i] {
			t.Errorf("line %d: source and phase %q, want %q", i, got, want[i])
		}
	}
}

// While the host's file names an exercise phase, the agent's container's requests on connections
// opened since are the exercised app's: recorded with Source "exercise" and that phase, on the
// proxy's clock. Before and after, they're the agent's as ever.
func TestExerciseStamped(t *testing.T) {
	e, write, _ := exerciseEnv(t, true)
	get := func() {
		e.client.CloseIdleConnections() // each its own connection, as the app's would be
		e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	}
	get()
	write(HostSpend{Exercise: "startup"})
	get()
	write(HostSpend{Exercise: "request:portal", Session: true})
	get()
	write(HostSpend{Grading: true})
	get()
	stamps(t, e.lines(4), [][2]string{{"", ""}, {ExerciseSource, "startup"}, {ExerciseSource, "request:portal"}, {"", ""}})
}

// A request sent on a connection the agent opened before the exercise began (a kept-alive tunnel)
// is the agent's, whatever the file says when it arrives: only connections accepted during the
// exercise carry the app's requests.
func TestExerciseOnlyNewConnections(t *testing.T) {
	e, write, _ := exerciseEnv(t, true)
	get := func() { e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey) }
	get() // opens the tunnel, kept alive
	write(HostSpend{Exercise: "request:portal"})
	get() // the same tunnel: the agent's
	e.client.CloseIdleConnections()
	get() // a new one: the app's
	stamps(t, e.lines(3), [][2]string{{"", ""}, {"", ""}, {ExerciseSource, "request:portal"}})
}

// Without an exercise in the case, the file's phase stamps nothing.
func TestExerciseNeedsTheCase(t *testing.T) {
	e, write, _ := exerciseEnv(t, false)
	write(HostSpend{Exercise: "request:portal"})
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	stamps(t, e.lines(1), [][2]string{{"", ""}})
}

// A file that can't be read, or is missing, once a phase was read stamps the request PhaseUnknown
// (never an earlier, possibly ended, phase); before any phase was read, the agent's as before.
func TestExerciseUnreadableFile(t *testing.T) {
	e, write, host := exerciseEnv(t, true)
	get := func() {
		e.client.CloseIdleConnections()
		e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	}
	if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	get()
	write(HostSpend{Exercise: "settle"})
	get()
	if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	get()
	write(HostSpend{Exercise: "settle"})
	if err := os.Remove(host); err != nil { // docker cp between removing and replacing it
		t.Fatal(err)
	}
	get()
	stamps(t, e.lines(4), [][2]string{{"", ""}, {ExerciseSource, "settle"}, {ExerciseSource, PhaseUnknown}, {ExerciseSource, PhaseUnknown}})
}

// The phase is read when the request arrives, before its body: a body still streaming when the
// phase changes doesn't move the request into the next phase.
func TestExercisePhaseAtArrival(t *testing.T) {
	e, write, _ := exerciseEnv(t, true)
	write(HostSpend{Exercise: "request:portal"})
	pr, pw := io.Pipe()
	req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/items", pr)
	req.Header.Set("Authorization", "Bearer "+phKey)
	req.ContentLength = 4
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := e.client.Do(req)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	_, _ = pw.Write([]byte("ab"))
	time.Sleep(300 * time.Millisecond) // the head is in: the proxy reads the body
	write(HostSpend{Exercise: "settle"})
	_, _ = io.Copy(pw, bytes.NewReader([]byte("cd")))
	pw.Close()
	<-done
	stamps(t, e.lines(1), [][2]string{{ExerciseSource, "request:portal"}})
}

// The app's requests as the phase moves on are each stamped with the phase at their arrival: the
// proxy closes each of the app's connections after its exchange, so a client that would keep one
// alive opens a new one, accepted in the later phase.
func TestExerciseKeepAliveFollowsPhase(t *testing.T) {
	e, write, _ := exerciseEnv(t, true)
	get := func() { e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey) }
	write(HostSpend{Exercise: "startup"})
	e.client.CloseIdleConnections()
	get()
	write(HostSpend{Exercise: "request:portal"})
	get() // the same connection, accepted in startup
	write(HostSpend{})
	get() // the exercise is over: never stamped again
	stamps(t, e.lines(3), [][2]string{{ExerciseSource, "startup"}, {ExerciseSource, "request:portal"}, {"", ""}})
}

// rawExchange writes raw on c and reads one response.
func rawExchange(t *testing.T, br *bufio.Reader, c net.Conn, raw string) {
	t.Helper()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatal(err)
	}
	var req *http.Request
	if strings.HasPrefix(raw, "CONNECT ") {
		req = &http.Request{Method: "CONNECT"} // no body follows its 200
	}
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatal(err)
	}
	if req == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// On the explicit proxy, a connection opened before the exercise stays the agent's: its later
// plain HTTP requests, and a CONNECT it sends once the phase is set (and the request inside the
// tunnel), aren't stamped; a connection opened after is. The transparent side likewise.
func TestExerciseConnectionsBeforeIt(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := newSideEnv(t, Config{HostSpendFile: host, HasExercise: true}, echoAuth)
	hostHdr := "api.vendor.test:" + strconv.Itoa(e.plainPort)
	ipHost := "127.0.0.1:" + strconv.Itoa(e.plainPort) // no lookup for the CONNECT
	get := "GET http://" + hostHdr + "/v1/me HTTP/1.1\r\nHost: " + hostHdr + "\r\n\r\n"

	old, err := net.Dial("tcp", e.explicit)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	oldR := bufio.NewReader(old)
	side, err := net.Dial("tcp", e.addr(e.plainPort))
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	sideR := bufio.NewReader(side)
	rawExchange(t, oldR, old, get)
	time.Sleep(100 * time.Millisecond) // the transparent connection is accepted before the phase is set
	write(HostSpend{Exercise: "request:portal"})
	rawExchange(t, oldR, old, get)                                                       // line 2: the agent's
	rawExchange(t, sideR, side, "GET /v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")      // line 3: the agent's
	rawExchange(t, oldR, old, "CONNECT "+ipHost+" HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n") // the tunnel: the agent's
	rawExchange(t, oldR, old, "GET /v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")        // line 4: inside it
	if _, body, err := e.explicitDo(get); err != nil {                                   // line 5: a new connection, the app's
		t.Fatal(err, body)
	}
	ls := e.lines(5)
	var got [][2]string
	for _, l := range ls {
		if l.Request.Method != "CONNECT" {
			got = append(got, [2]string{l.Request.Source, l.Request.Phase})
		}
	}
	want := [][2]string{{"", ""}, {"", ""}, {"", ""}, {"", ""}, {ExerciseSource, "request:portal"}}
	if len(got) != len(want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: %q, want %q (all %q)", i, got[i], want[i], got)
		}
	}
}

// Once the exercise is over (a read finds no phase after one named one), nothing is stamped again,
// not even PhaseUnknown on a file caught mid-write by grading's own writes.
func TestExerciseOverStaysOver(t *testing.T) {
	e, write, host := exerciseEnv(t, true)
	get := func() {
		e.client.CloseIdleConnections()
		e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	}
	write(HostSpend{Exercise: "settle"})
	get()
	write(HostSpend{Grading: true})
	get()
	if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	get()
	write(HostSpend{Exercise: "settle"})
	get()
	stamps(t, e.lines(4), [][2]string{{ExerciseSource, "settle"}, {"", ""}, {"", ""}, {"", ""}})
}

// A connection accepted while the host's file couldn't be read is uncertain for good: its
// requests while an exercise runs are stamped PhaseUnknown (which voids the exercise), never the
// agent's nor an ordinary phase, before or after a phase was first read.
func TestExerciseUncertainAcceptance(t *testing.T) {
	for _, before := range []bool{true, false} {
		e, write, host := exerciseEnv(t, true)
		if !before {
			write(HostSpend{Exercise: "startup"})
			e.client.CloseIdleConnections()
			e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
		}
		if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial("tcp", e.proxy.Host)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond) // accepted while the file is unreadable
		write(HostSpend{Exercise: "request:portal"})
		br := bufio.NewReader(c)
		rawExchange(t, br, c, "GET http://api.vendor.test/v1/items HTTP/1.1\r\nHost: api.vendor.test\r\n\r\n")
		c.Close()
		ls := e.lines(map[bool]int{true: 1, false: 2}[before])
		last := ls[len(ls)-1]
		if last.Request.Source != ExerciseSource || last.Request.Phase != PhaseUnknown {
			t.Errorf("before a phase %v: line %+v", before, last.Request)
		}
	}
}

// A transparent connection's request the proxy refuses is still stamped as the app's when the
// connection was accepted during the exercise.
func TestExerciseRefusalStamped(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	b, _ := json.Marshal(HostSpend{Exercise: "request:portal"})
	if err := os.WriteFile(host, b, 0o600); err != nil {
		t.Fatal(err)
	}
	e := newSideEnv(t, Config{HostSpendFile: host, HasExercise: true}, echoAuth)
	if _, _, err := e.plainDo(e.plainPort, "GET /v1/me HTTP/1.1\r\nHost: [::1]\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	ls := e.lines(1)
	if q := ls[0].Request; q.Status != http.StatusBadRequest || q.Source != ExerciseSource || q.Phase != "request:portal" {
		t.Errorf("line %+v", q)
	}
}

// The run's token, named by the host's file from the exercise's start, is never a secret: a
// vendor's echo of it in a field named like one is kept in the record and not reported as an
// unrecognized secret; a random value beside it still is.
func TestExerciseRunTokenIsNoSecret(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	tok, other := "sxtk3j9x2m7q1z8w", fakeKey("", 24)
	reply := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"token":"`+tok+`","api_key":"`+other+`"}`)
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, HostSpendFile: host, HasExercise: true})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": reply})
	b, _ := json.Marshal(HostSpend{Exercise: "startup", RunToken: tok})
	if err := os.WriteFile(host, b, 0o600); err != nil {
		t.Fatal(err)
	}
	e.client.CloseIdleConnections()
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	l := e.lines(1)[0]
	if !strings.Contains(string(l.Request.RespBody), `"token":"`+tok+`"`) || strings.Contains(string(l.Request.RespBody), other) {
		t.Errorf("response body %s", l.Request.RespBody)
	}
	if len(l.Unrecognized) != 1 || l.Unrecognized[0].Name != "api_key" {
		t.Errorf("unrecognized %+v", l.Unrecognized)
	}
}
