package proxy

import (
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
