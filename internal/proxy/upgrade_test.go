package proxy

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
)

// switcher is an upstream that switches protocols whenever it's asked to: to what the client
// asked for, or to "raw" when it asked for a WebSocket. Asked for nothing, it answers "plain".
func switcher(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		proto := r.Header.Get("Upgrade")
		switch proto {
		case "":
			fmt.Fprint(w, "plain")
			return
		case "websocket":
			proto = "raw"
		}
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + proto + "\r\n\r\nspliced")
		brw.Flush()
	}
}

// Only a WebSocket upgrade leaves the proxy: any other Upgrade (h2c, a custom protocol) is
// dropped from the request, so the upstream answers it as plain HTTP and no unrecorded raw stream
// is spliced, on the transparent side and the explicit proxy alike; and an upstream that switches
// a WebSocket request to another protocol gets a 502, recorded as one.
func TestOnlyWebSocketUpgrades(t *testing.T) {
	e := newSideEnv(t, Config{}, switcher(t))
	pp := strconv.Itoa(e.plainPort)
	host := "Host: api.vendor.test:" + pp + "\r\n"
	for _, c := range []struct {
		name, raw string
		status    int
	}{
		{"h2c", "GET /a HTTP/1.1\r\n" + host + "Connection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQCAAAAAAIAAAAA\r\n\r\n", 200},
		{"custom", "GET /b HTTP/1.1\r\n" + host + "Connection: Upgrade\r\nUpgrade: raw\r\n\r\n", 200},
		{"h2c before websocket", "GET /c HTTP/1.1\r\n" + host + "Connection: Upgrade\r\nUpgrade: h2c\r\nUpgrade: websocket\r\n\r\n", 502},
		{"websocket switched to raw", "GET /d HTTP/1.1\r\n" + host + "Connection: Upgrade\r\nUpgrade: websocket\r\n\r\n", 502},
	} {
		resp, body, err := e.plainDo(e.plainPort, c.raw)
		if err != nil || resp.StatusCode != c.status || c.status == 200 && body != "plain" {
			t.Errorf("%s: %v %v %q, want %d", c.name, resp, err, body, c.status)
		}
	}
	ls := e.lines(4)
	for i, want := range []int{200, 200, 502, 502} {
		if ls[i].Request.Status != want {
			t.Errorf("line %d (%s): status %d, want %d", i, ls[i].Request.URL, ls[i].Request.Status, want)
		}
	}
	// The explicit proxy, in absolute form.
	resp, body, err := e.explicitDo("GET http://api.vendor.test:" + pp + "/f HTTP/1.1\r\n" + host + "Connection: Upgrade\r\nUpgrade: h2c\r\n\r\n")
	if err != nil || resp.StatusCode != 200 || body != "plain" {
		t.Errorf("explicit proxy: %v %v %q", resp, err, body)
	}
}
