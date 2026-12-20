package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// providerEnv is a proxy whose harness's model API is api.model.test (its provider host, the
// harness key swapped there), with telemetry.model.test a harness host that isn't the provider's,
// and vendor.test the agent's. The backoff is shrunk to milliseconds.
func providerEnv(t *testing.T, hosts map[string]http.HandlerFunc) *testEnv {
	t.Helper()
	cfg := Config{
		HarnessHosts:  []string{"api.model.test", "telemetry.model.test"},
		ProviderHosts: []string{"api.model.test"},
		Credentials: []Credential{{Name: HarnessCredential, Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.model.test", "/*")}}},
		Harness: callsTo("api.model.test", "/v1beta/models/{model}:streamGenerateContent"),
	}
	e := newEnv(t, cfg, hosts)
	pr := e.p.provider
	pr.base, pr.max, pr.window, pr.idle = 2*time.Millisecond, 20*time.Millisecond, 2*time.Second, time.Minute
	return e
}

// refusing answers its first n requests with status (and, if set, a Retry-After), then 200 with
// a stream of three events, counting every request.
func refusing(n int32, status int, retryAfter string, count *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) <= n {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: {\"n\":%d}\n\n", i)
			w.(http.Flusher).Flush()
		}
	}
}

func readWaits(t *testing.T, dir string) []ProviderWait {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, ProviderWaitsFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []ProviderWait
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var w ProviderWait
		if err := json.Unmarshal(sc.Bytes(), &w); err != nil {
			t.Fatalf("%s: %v", sc.Text(), err)
		}
		out = append(out, w)
	}
	return out
}

const modelPath = "https://api.model.test/v1beta/models/m:streamGenerateContent?alt=sse"

func modelCall(e *testEnv) (*http.Response, []byte) {
	return e.post(modelPath, "application/json", []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`), "X-Goog-Api-Key", phHKey)
}

// A burst of 429s (and of 503s) at the model API is held from the harness: the proxy sends the call
// again after each, with the same body and the real key, and the harness gets the 200 stream whole,
// once. The line records the retries and the wait, and the waits file each retry as it began.
func TestProviderBurstHeld(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		var count atomic.Int32
		e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": refusing(3, status, "", &count)})
		resp, body := modelCall(e)
		if resp.StatusCode != 200 || strings.Count(string(body), "data: ") != 3 {
			t.Fatalf("%d: the harness got %d %q", status, resp.StatusCode, body)
		}
		if n := count.Load(); n != 4 {
			t.Errorf("%d: %d upstream calls, want 4", status, n)
		}
		e.mu.Lock()
		for i, r := range e.seen {
			if r.Header.Get("X-Goog-Api-Key") != realHKey || string(e.bodies[i]) != `{"contents":[{"parts":[{"text":"hi"}]}]}` {
				t.Errorf("%d: try %d went with %q %q", status, i, r.Header.Get("X-Goog-Api-Key"), e.bodies[i])
			}
		}
		e.mu.Unlock()
		l := e.lines(1)[0].Request
		if l.Status != 200 || l.ProviderRetries != 3 || l.ProviderWaitMS < 0 || l.ProviderGaveUp {
			t.Errorf("%d: line %+v", status, l)
		}
		ws := readWaits(t, e.dir)
		if len(ws) != 3 {
			t.Fatalf("%d: waits %+v", status, ws)
		}
		for i, w := range ws {
			if w.Host != "api.model.test" || w.Call != 1 || w.Status != status || w.Attempt != i+1 || w.WaitMS > 20 || w.GaveUp || w.EndedMS != nil {
				t.Errorf("%d: wait %d: %+v", status, i, w)
			}
		}
		assertNoSecrets(t, e.dir, realHKey)
	}
}

// Only the provider's 429 and 503 to the harness's model calls are held: another status, the
// agent's own traffic to another host, and the harness's traffic to a host that isn't its
// provider's get the refusal at once.
func TestProviderOnlyModelCallsHeld(t *testing.T) {
	cases := []struct {
		name, url string
		status    int
	}{
		{"a 500", modelPath, 500},
		{"a 403", modelPath, 403},
		{"a 529", modelPath, 529},
		{"the agent's 429", "https://vendor.test/v1/x", 429},
		{"telemetry's 429", "https://telemetry.model.test/log", 429},
	}
	for _, c := range cases {
		var count atomic.Int32
		h := refusing(5, c.status, "", &count)
		e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": h, "vendor.test": h, "telemetry.model.test": h})
		resp, _ := e.post(c.url, "application/json", []byte(`{}`), "X-Goog-Api-Key", phHKey)
		if resp.StatusCode != c.status || count.Load() != 1 {
			t.Errorf("%s: %d after %d calls", c.name, resp.StatusCode, count.Load())
		}
		if l := e.lines(1)[0].Request; l.ProviderRetries != 0 || l.ProviderWaitMS != 0 || l.ProviderGaveUp {
			t.Errorf("%s: line %+v", c.name, l)
		}
	}
}

// Once the streak's window has run out, the proxy passes the refusal on (the line and the waits
// file say it gave up), and the next refused call in that streak gets its refusal at once; an
// answer that isn't a refusal ends the streak, so the next refusal is held again.
func TestProviderWindowRunsOut(t *testing.T) {
	var count atomic.Int32
	var refuse atomic.Bool
	refuse.Store(true)
	e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if refuse.Load() {
			w.WriteHeader(429)
			return
		}
		io.WriteString(w, "{}")
	}})
	e.p.provider.window = 60 * time.Millisecond
	start := time.Now()
	resp, _ := modelCall(e)
	if resp.StatusCode != 429 || count.Load() < 2 {
		t.Fatalf("got %d after %d calls", resp.StatusCode, count.Load())
	}
	if d := time.Since(start); d < 60*time.Millisecond || d > 2*time.Second {
		t.Errorf("held %s, want about the window", d)
	}
	l := e.lines(1)[0].Request
	if !l.ProviderGaveUp || l.ProviderRetries < 1 {
		t.Errorf("line %+v", l)
	}
	ws := readWaits(t, e.dir)
	if last := ws[len(ws)-1]; !last.GaveUp || last.Status != 429 {
		t.Errorf("last wait %+v", last)
	}
	before := count.Load()
	if resp, _ := modelCall(e); resp.StatusCode != 429 || count.Load() != before+1 {
		t.Errorf("in the spent streak: %d after %d calls; waits %+v", resp.StatusCode, count.Load()-before, readWaits(t, e.dir))
	}
	// Passed on at once, it's still flagged as given up: the provider's refusal, not the harness's
	// own trouble.
	if l := e.lines(2)[1].Request; !l.ProviderGaveUp || l.ProviderRetries != 0 {
		t.Errorf("the spent streak's line: %+v", l)
	}
	refuse.Store(false)
	if resp, _ := modelCall(e); resp.StatusCode != 200 {
		t.Fatalf("after the burst: %d", resp.StatusCode)
	}
	refuse.Store(true)
	before = count.Load()
	go func() { time.Sleep(20 * time.Millisecond); refuse.Store(false) }()
	if resp, _ := modelCall(e); resp.StatusCode != 200 || count.Load() < before+2 {
		t.Errorf("a new streak: %d after %d calls", resp.StatusCode, count.Load()-before)
	}
}

// Streaks are by host and path: another model's answers on the same host don't end a refused
// model's streak, and a request's own first refusal bounds its wait too.
func TestProviderStreaksByPath(t *testing.T) {
	pr := &providerRetry{base: time.Millisecond, max: time.Millisecond, window: time.Minute, idle: time.Hour, streaks: map[string]*providerStreak{}}
	t0 := time.Now()
	if _, give := pr.plan("h/neon", t0, t0, 1, 0); give {
		t.Fatal("gave up at once")
	}
	pr.answered("h/lite")
	if _, give := pr.plan("h/neon", t0.Add(61*time.Second), t0.Add(61*time.Second), 1, 0); !give {
		t.Error("another path's answer reset the streak")
	}
	pr.answered("h/neon")
	late := t0.Add(2 * time.Minute)
	if _, give := pr.plan("h/neon", late, late.Add(-61*time.Second), 1, 0); !give {
		t.Error("a request's own first refusal didn't bound it")
	}
	// The wait doubles, in its upper half, up to max; a Retry-After raises it to max at most; the
	// last is cut to end at the window.
	pr = &providerRetry{base: 4 * time.Second, max: 30 * time.Second, window: time.Hour, idle: time.Hour, streaks: map[string]*providerStreak{}}
	for attempt, want := range map[int]time.Duration{1: 4 * time.Second, 2: 8 * time.Second, 3: 16 * time.Second, 4: 30 * time.Second, 9: 30 * time.Second} {
		w, _ := pr.plan(fmt.Sprint("k", attempt), t0, t0, attempt, 0)
		if w < want/2 || w > want {
			t.Errorf("attempt %d: %s, want %s to %s", attempt, w, want/2, want)
		}
	}
	if w, _ := pr.plan("ra", t0, t0, 1, 20*time.Second); w != 20*time.Second {
		t.Errorf("Retry-After 20s: %s", w)
	}
	if w, _ := pr.plan("ra2", t0, t0, 1, time.Hour); w != 30*time.Second {
		t.Errorf("Retry-After an hour: %s", w)
	}
	pr.window = 10 * time.Second
	if w, _ := pr.plan("cut", t0, t0.Add(-8*time.Second), 3, 0); w != 2*time.Second {
		t.Errorf("the last wait: %s, want the 2s left", w)
	}
}

// A Retry-After is read as seconds or a date.
func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{"": 0, "7": 7 * time.Second, "-1": 0, "x": 0,
		"Tue, 15 Dec 2026 22:00:30 GMT": 30 * time.Second, "Tue, 15 Dec 2026 21:00:00 GMT": 0} {
		if got := retryAfter(http.Header{"Retry-After": {v}}, now); got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
	}
}

// The harness's leaving ends the wait at once: the call isn't sent again, and the waits file says
// how long the cut wait lasted.
func TestProviderWaitEndsWithTheClient(t *testing.T) {
	var count atomic.Int32
	e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": refusing(100, 429, "", &count)})
	e.p.provider.base, e.p.provider.max = 10*time.Second, 10*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", modelPath, strings.NewReader(`{}`))
	req.Header.Set("X-Goog-Api-Key", phHKey)
	start := time.Now()
	if _, err := e.client.Do(req); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	var ws []ProviderWait
	for i := 0; i < 200; i++ {
		if ws = readWaits(t, e.dir); len(ws) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(ws) != 2 || ws[1].EndedMS == nil || *ws[1].EndedMS > 5000 || count.Load() != 1 {
		t.Errorf("waits %+v after %d calls", ws, count.Load())
	}
	// A wait cut short sent nothing again.
	if l := e.lines(1)[0].Request; l.ProviderRetries != 0 || l.ProviderWaitMS <= 0 {
		t.Errorf("line %+v", l)
	}
}

// Shutdown doesn't wait out a held call's backoff.
func TestProviderWaitEndsAtShutdown(t *testing.T) {
	var count atomic.Int32
	e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": refusing(100, 429, "", &count)})
	e.p.provider.base, e.p.provider.max = time.Minute, time.Minute
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req, _ := http.NewRequest("POST", modelPath, strings.NewReader(`{}`))
		if resp, err := e.client.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	for i := 0; i < 200 && count.Load() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e.p.Shutdown(ctx)
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("Shutdown took %s", d)
	}
	wg.Wait()
}

// A 200 whose stream breaks partway is never sent again: the harness gets what came, and the
// upstream saw one call.
func TestProviderNeverRetriesAStartedStream(t *testing.T) {
	var count atomic.Int32
	e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"n\":0}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}})
	req, _ := http.NewRequest("POST", modelPath, strings.NewReader(`{}`))
	resp, err := e.client.Do(req)
	if err == nil {
		io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if count.Load() != 1 {
		t.Errorf("%d upstream calls", count.Load())
	}
}

// A body the proxy streamed (past what it holds) is never sent again: its refusal goes to the
// harness at once.
func TestProviderStreamedBodyNotHeld(t *testing.T) {
	var count atomic.Int32
	e := providerEnv(t, map[string]http.HandlerFunc{"api.model.test": refusing(5, 429, "", &count)})
	if !e.p.holdsProvider(&entry{harness: true, host: "api.model.test:443", u: mustURL(modelPath)}) {
		t.Fatal("a whole body isn't held")
	}
	for _, en := range []*entry{
		{harness: true, host: "api.model.test:443", rest: &countingReader{}},
		{harness: true, strict: true, host: "api.model.test:443"},
		{harness: false, host: "api.model.test:443"},
		{harness: true, host: "telemetry.model.test:443"},
		{harness: true, host: "api.model.test:443", missKey: "k"},
	} {
		if e.p.holdsProvider(en) {
			t.Errorf("held: %+v", en)
		}
	}
}

// provider_hosts must be harness hosts.
func TestProviderHostsAreHarnessHosts(t *testing.T) {
	c := Config{OutDir: t.TempDir(), HarnessHosts: []string{"api.model.test/v1/*"}, ProviderHosts: []string{"api.model.test"}}
	if err := c.Validate(); err != nil {
		t.Errorf("a harness host with a path: %v", err)
	}
	c.ProviderHosts = []string{"vendor.test"}
	if err := c.Validate(); err == nil {
		t.Error("a provider host that isn't the harness's was accepted")
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
