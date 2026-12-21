package proxy

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// stageEnv is a proxy that stamps stages (Config.StampStage) from the host's file.
func stageEnv(t *testing.T) (*testEnv, func(HostSpend), string) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, HostSpendFile: host, StampStage: true})
	return newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo}), write, host
}

func stages(t *testing.T, ls []Line, want ...string) {
	t.Helper()
	for i, l := range ls {
		if i < len(want) && l.Request.Stage != want[i] {
			t.Errorf("line %d (%s %s): stage %q, want %q", i, l.Request.Method, l.Request.URL, l.Request.Stage, want[i])
		}
	}
}

// Each of the agent's container's requests is stamped with the stage its connection was accepted
// in: the session's before the host names a grading command, the command's on a connection opened
// after it did. A connection the session opened (kept alive, a tunnel) stays the session's, however
// late a request on it arrives.
func TestStageStamped(t *testing.T) {
	e, write, _ := stageEnv(t)
	get := func() { e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey) }
	get() // no file yet: the session's; its tunnel kept alive
	write(HostSpend{Grade: "tests"})
	get() // the session's tunnel: still the session's
	e.client.CloseIdleConnections()
	get() // a connection of the command's
	write(HostSpend{Grade: "lint"})
	e.client.CloseIdleConnections()
	get()
	stages(t, e.lines(4), rec.StageSession, rec.StageSession, rec.StageGradePrefix+"tests", rec.StageGradePrefix+"lint")
}

// The host's file unreadable once it was seen: the stage is unknown (the runner places such a
// request as one with no stamp), never the last one read.
func TestStageUnreadableFile(t *testing.T) {
	e, write, host := stageEnv(t)
	write(HostSpend{Grade: "tests"})
	if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.client.CloseIdleConnections()
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	stages(t, e.lines(1), rec.StageUnknown)
}

// Without StampStage nothing is stamped; StampStage needs the host's file.
func TestStageNeedsTheConfig(t *testing.T) {
	e, write := exerciseEnvNoStage(t)
	write(HostSpend{Grade: "tests"})
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	stages(t, e.lines(1), "")
	if err := (&Config{OutDir: t.TempDir(), StampStage: true}).Validate(); err == nil {
		t.Error("stamp_stage without host_spend_file validated")
	}
}

func exerciseEnvNoStage(t *testing.T) (*testEnv, func(HostSpend)) {
	e, write, _ := exerciseEnv(t, false)
	return e, write
}

// On the explicit proxy, a connection opened in the session stays the session's: its later plain
// HTTP requests, a CONNECT it sends once a grading command began (and the request inside the
// tunnel). The transparent side likewise. A connection opened after the host named the command is
// the command's. And a CONNECT that carries no request and closes after the write is recorded in
// the stage it arrived in.
func TestStageConnectionsBeforeIt(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := newSideEnv(t, Config{HostSpendFile: host, StampStage: true}, echoAuth)
	hostHdr := "api.vendor.test:" + strconv.Itoa(e.plainPort)
	ipHost := "127.0.0.1:" + strconv.Itoa(e.plainPort)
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
	idle, err := net.Dial("tcp", e.explicit) // a CONNECT it will send no request in
	if err != nil {
		t.Fatal(err)
	}
	idleR := bufio.NewReader(idle)
	rawExchange(t, oldR, old, get)
	rawExchange(t, idleR, idle, "CONNECT "+ipHost+" HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n")
	time.Sleep(100 * time.Millisecond) // the transparent connection is accepted before the write
	write(HostSpend{Grade: "tests"})
	rawExchange(t, oldR, old, get)                                                       // the session's
	rawExchange(t, sideR, side, "GET /v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")      // the session's
	rawExchange(t, oldR, old, "CONNECT "+ipHost+" HTTP/1.1\r\nHost: "+ipHost+"\r\n\r\n") // the tunnel: the session's
	rawExchange(t, oldR, old, "GET /v1/me HTTP/1.1\r\nHost: "+hostHdr+"\r\n\r\n")        // inside it
	idle.Close()                                                                         // its CONNECT line, now
	if _, body, err := e.explicitDo(get); err != nil {                                   // a new connection: the command's
		t.Fatal(err, body)
	}
	ls := e.lines(6)
	var reqs, connects []string
	for _, l := range ls {
		if l.Request.Method == "CONNECT" {
			connects = append(connects, l.Request.Stage)
		} else {
			reqs = append(reqs, l.Request.Stage)
		}
	}
	s, g := rec.StageSession, rec.StageGradePrefix+"tests"
	if want := []string{s, s, s, s, g}; strings.Join(reqs, ",") != strings.Join(want, ",") {
		t.Errorf("requests' stages %q, want %q", reqs, want)
	}
	if len(connects) != 1 || connects[0] != s {
		t.Errorf("the idle CONNECT's stage %q, want the session's", connects)
	}
}
