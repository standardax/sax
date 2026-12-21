package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
)

// meterPrices are the test's prices, by the names the APIs use.
var meterPrices = map[string]HarnessPrice{
	"claude-sonnet-5-5":     {Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15, WebSearch: 10},
	"claude-haiku-5-5":      {Input: 1, CachedInput: 0.1, CacheWrite: 1.25, Output: 5},
	"gpt-6.2-sol":           {Input: 2, CachedInput: 0.2, CacheWrite: 2, Output: 10, WebSearch: 25},
	"qwen/qwen3-coder-next": {Input: 0.5, CachedInput: 0.05, CacheWrite: 0.5, Output: 2},
	"gemini-4-neon":         {Input: 2, CachedInput: 0.2, CacheWrite: 2, Output: 12, WebSearch: 35},
}

// meterEnv is a proxy whose harness key reaches api.model.test's calls, each metered as its path
// says, under cap, answered by serve.
func meterEnv(t *testing.T, cap float64, serve http.HandlerFunc) *testEnv {
	t.Helper()
	return newEnv(t, meterConfig(cap), map[string]http.HandlerFunc{"api.model.test": serve})
}

func meterConfig(cap float64) Config {
	calls := []HarnessCall{
		{Method: "POST", Host: "api.model.test", Path: "/v1/messages", Meter: MeterAnthropic},
		{Method: "POST", Host: "api.model.test", Path: "/v1/responses", Meter: MeterOpenAIResponses},
		{Method: "GET", Host: "api.model.test", Path: "/v1/responses", WebSocket: true, Meter: MeterOpenAIResponses},
		{Method: "POST", Host: "api.model.test", Path: "/v1/chat/completions", Meter: MeterOpenAIChat},
		{Method: "POST", Host: "api.model.test", Path: "/v1beta/models/{model}:streamGenerateContent", Meter: MeterGemini},
		{Method: "POST", Host: "api.model.test", Path: "/v1/alpha/search", Meter: MeterPerCall, PerCallUSD: 0.025},
		{Method: "POST", Host: "api.model.test", Path: "/v1/messages/count_tokens"},
	}
	cfg := Config{
		HarnessHosts: []string{"api.model.test"},
		Credentials: []Credential{{Name: HarnessCredential, Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.model.test", "/*")}}},
		Harness: &HarnessKey{Calls: calls, CapUSD: cap, Prices: meterPrices,
			Ceiling: HarnessPrice{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15, WebSearch: 35}},
	}
	return cfg
}

// fixture serves testdata/harnessmeter/<name> with its content type.
func fixture(t *testing.T, w http.ResponseWriter, name string) {
	b, err := os.ReadFile(filepath.Join("testdata", "harnessmeter", name))
	if err != nil {
		t.Error(err)
		return
	}
	ct := "application/json"
	if strings.HasSuffix(name, ".sse") {
		ct = "text/event-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Write(b)
}

func (e *testEnv) harnessSpend() HarnessSpend {
	e.t.Helper()
	var hs HarnessSpend
	b, err := os.ReadFile(filepath.Join(e.dir, HarnessSpendFile))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &hs); err != nil {
		e.t.Fatal(err)
	}
	return hs
}

func (e *testEnv) harnessCall(path, body string) (*http.Response, []byte) {
	return e.post("https://api.model.test"+path, "application/json", []byte(body), "X-Api-Key", phHKey)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// The proxy meters each API's answer as it passes, streamed or whole, from the provider's own
// usage, priced with the table: the Messages API (cache reads and writes, 1-hour writes at twice
// the input rate, server-side searches), Responses (cached input, billed searches but not page
// reads), Chat Completions (the stream's usage chunk), Gemini (a stream's last usageMetadata, its
// thoughts, a grounded answer as one search; a stream without alt=sse, an array), and a per-call
// price. A model's date suffix is dropped to find its price; a model the table lacks is priced at
// its highest rates and counted unpriced. An error answer bills nothing; a token count isn't
// metered. Every metered call goes upstream asking for an unencoded answer.
func TestHarnessMeterReadsEachAPI(t *testing.T) {
	var mu sync.Mutex
	var encodings []string
	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" { // metered calls only
			mu.Lock()
			encodings = append(encodings, r.Header.Get("Accept-Encoding"))
			mu.Unlock()
		}
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(b), "fail"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(529)
			io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error"}}`)
		case strings.Contains(string(b), "unknown-model"):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"type":"message","model":"claude-new-9","usage":{"input_tokens":1000000,"output_tokens":0}}`)
		case r.URL.Path == "/v1/messages" && strings.Contains(string(b), `"stream":true`):
			fixture(t, w, "anthropic.sse")
		case r.URL.Path == "/v1/messages":
			fixture(t, w, "anthropic.json")
		case r.URL.Path == "/v1/messages/count_tokens":
			io.WriteString(w, `{"input_tokens":999999}`)
		case r.URL.Path == "/v1/responses" && strings.Contains(string(b), `"stream":true`):
			fixture(t, w, "responses.sse")
		case r.URL.Path == "/v1/responses":
			fixture(t, w, "responses.json")
		case r.URL.Path == "/v1/chat/completions":
			fixture(t, w, "chat.sse")
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent") && r.URL.Query().Get("alt") == "sse":
			fixture(t, w, "gemini.sse")
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			fixture(t, w, "gemini-array.json")
		case r.URL.Path == "/v1/alpha/search":
			io.WriteString(w, `{"results":[]}`)
		}
	})
	for _, c := range []struct {
		path, body string
		usd        float64
		model      string
	}{
		{"/v1/messages", `{"model":"claude-sonnet-5-5","stream":true}`, 0.044036, "claude-sonnet-5-5-20261101"},
		{"/v1/messages", `{"model":"claude-haiku-5-5"}`, 0.0015, "claude-haiku-5-5"},
		{"/v1/messages/count_tokens", `{"model":"claude-haiku-5-5"}`, 0, ""},
		{"/v1/messages", `{"model":"fail"}`, 0, ""},
		{"/v1/responses", `{"model":"gpt-6.2-sol","stream":true}`, 0.043, "gpt-6.2-sol-2026-11-01"},
		{"/v1/responses", `{"model":"gpt-6.2-sol"}`, 0.003, "gpt-6.2-sol"},
		{"/v1/chat/completions", `{"model":"qwen/qwen3-coder-next","stream":true,"stream_options":{"include_usage":true}}`, 0.0072, "qwen/qwen3-coder-next"},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{}`, 0.0512, "gemini-4-neon"},
		{"/v1beta/models/gemini-4-neon:streamGenerateContent", `{}`, 0.0162, "gemini-4-neon"},
		{"/v1/alpha/search", `{"q":"x"}`, 0.025, ""},
		{"/v1/messages", `{"model":"unknown-model"}`, 3, "claude-new-9"},
	} {
		before := e.harnessSpend()
		resp, body := e.harnessCall(c.path, c.body)
		if c.body != `{"model":"fail"}` && resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", c.path, resp.StatusCode, body)
		}
		after := e.harnessSpend()
		if got := after.USD - before.USD; !near(got, c.usd) {
			t.Errorf("%s %s: metered $%.6f, want $%.6f", c.path, c.body, got, c.usd)
		}
		if c.model != "" {
			if ms := after.Models[c.model]; ms == nil || ms.Calls == 0 {
				t.Errorf("%s: no calls under %q: %+v", c.path, c.model, after.Models)
			}
		}
	}
	hs := e.harnessSpend()
	if hs.Calls != 9 || hs.Unmetered != 0 || hs.Unpriced != 1 || hs.Refused != 0 {
		t.Errorf("spend %+v", hs)
	}
	if ms := hs.Models["claude-sonnet-5-5-20261101"]; ms == nil || ms.Input != 32012 || ms.Cached != 30000 || ms.CacheWrite != 2000 || ms.Output != 350 || ms.Searches != 2 {
		t.Errorf("the Messages stream's tokens: %+v", ms)
	}
	if ms := hs.Models["gpt-6.2-sol-2026-11-01"]; ms == nil || ms.Searches != 1 {
		t.Errorf("a page read billed as a search: %+v", ms)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, enc := range encodings {
		if enc != "identity" {
			t.Errorf("a metered call asked for %q", enc)
		}
	}
	assertNoSecrets(t, e.dir, realHKey)
}

// A metered answer the proxy can't count is unmetered: a Chat Completions stream with no usage, a
// Gemini stream that ends before its finishing chunk, a Messages stream cut before its end. One
// the provider compressed anyway (whole or streamed) is decoded and counted, and a stream whose
// last event has no blank line after it is read to its end.
func TestHarnessMeterUnmetered(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "harnessmeter", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1/chat/completions":
			fixture(t, w, "chat-nousage.sse")
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			g := read("gemini.sse")
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write(g[:bytes.Index(g, []byte("\n\n"))+2]) // ends cleanly before its finishing chunk
		case r.URL.Path == "/v1/messages" && strings.Contains(string(b), "notrail"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write(bytes.TrimRight(read("anthropic.sse"), "\n"))
		case r.URL.Path == "/v1/messages":
			a := read("anthropic.sse")
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write(a[:bytes.Index(a, []byte("event: message_delta"))])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case r.URL.Path == "/v1/responses":
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			name, ct := "responses.json", "application/json"
			if r.URL.Query().Get("stream") != "" {
				name, ct = "responses.sse", "text/event-stream"
			}
			zw.Write(read(name))
			zw.Close()
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(buf.Bytes())
		}
	})
	check := func(what string, calls, unmetered int, usd float64) {
		t.Helper()
		if hs := e.harnessSpend(); hs.Calls != calls || hs.Unmetered != unmetered || !near(hs.USD, usd) {
			t.Errorf("%s: %+v, want %d calls, %d unmetered, $%v", what, hs, calls, unmetered, usd)
		}
	}
	e.harnessCall("/v1/chat/completions", `{"model":"qwen/qwen3-coder-next","stream":true}`)
	check("a stream with no usage", 0, 1, 0)
	e.harnessCall("/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{}`)
	// What a cut call read is counted (S2-SA4-3): the first chunk's usage and its search.
	gem := meterPrices["gemini-4-neon"].price().Cost(price.Tokens{Input: 3000, Output: 5, Searches: 1})
	check("a Gemini stream without its finish", 0, 2, gem)
	req, _ := http.NewRequest("POST", "https://api.model.test/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5-5","stream":true}`))
	req.Header.Set("X-Api-Key", phHKey)
	if resp, err := e.client.Do(req); err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	// Cut after message_start: what it read is counted (S2-SA4-3), and the call is unmetered.
	cut := meterPrices["claude-sonnet-5-5"].price().Cost(price.Tokens{Input: 32012, Cached: 30000, CacheWrite: 2000, CacheWrite1h: 1000, Output: 1})
	check("a cut stream", 0, 3, gem+cut)
	e.harnessCall("/v1/messages", `{"model":"claude-sonnet-5-5","stream":true,"x":"notrail"}`)
	check("a stream with no blank line at its end", 1, 3, gem+cut+0.044036)
	e.harnessCall("/v1/responses", `{"model":"gpt-6.2-sol"}`)
	check("a compressed answer", 2, 3, gem+cut+0.044036+0.003)
	e.harnessCall("/v1/responses?stream=1", `{"model":"gpt-6.2-sol","stream":true}`)
	check("a compressed stream", 3, 3, gem+cut+0.044036+0.003+0.043)
}

// Under a cap, metered calls from any client (two processes at once) stop once their spend reaches
// it: every later one is refused with the spend cap's 402, recorded "harness spend cap", never
// sent; a call that bills nothing (a token count) still goes. An unmetered call closes the cap
// too, since the spend is then unknown.
func TestHarnessMeterCap(t *testing.T) {
	var mu sync.Mutex
	sent := 0
	e := meterEnv(t, 0.1, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/messages/count_tokens":
			io.WriteString(w, `{"input_tokens":1}`)
		case "/v1/chat/completions":
			fixture(t, w, "chat-nousage.sse")
		default:
			fixture(t, w, "anthropic.sse")
		}
	})
	other := &http.Client{Transport: e.client.Transport.(*http.Transport).Clone()} // another process's connections
	call := func(c *http.Client) int {
		req, _ := http.NewRequest("POST", "https://api.model.test/v1/messages", strings.NewReader(`{"model":"claude-sonnet-5-5","stream":true}`))
		req.Header.Set("X-Api-Key", phHKey)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusPaymentRequired && string(b) != rec.SpendCapBody {
			t.Errorf("the cap's refusal: %s", b)
		}
		return resp.StatusCode
	}
	got := []int{call(e.client), call(other), call(e.client), call(other)}
	if want := []int{200, 200, 200, 402}; !equalInts(got, want) {
		t.Fatalf("statuses %v, want %v (each call $0.044, cap $0.10)", got, want)
	}
	if resp, _ := e.harnessCall("/v1/messages/count_tokens", `{}`); resp.StatusCode != 200 {
		t.Errorf("a token count past the cap: %d", resp.StatusCode)
	}
	hs := e.harnessSpend()
	if hs.Refused != 1 || hs.Calls != 3 || hs.CapUSD != 0.1 || !near(hs.USD, 3*0.044036) {
		t.Errorf("spend %+v", hs)
	}
	if sent != 4 {
		t.Errorf("the provider saw %d calls, want 4", sent)
	}
	ls := e.lines(5)
	if ls[3].Request.Refused != rec.RefusedHarnessSpendCap || ls[4].Request.Refused != "" {
		t.Errorf("refusals %q %q", ls[3].Request.Refused, ls[4].Request.Refused)
	}

	u := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) { fixture(t, w, "chat-nousage.sse") })
	if resp, _ := u.harnessCall("/v1/chat/completions", `{"model":"qwen/qwen3-coder-next","stream":true}`); resp.StatusCode != 200 {
		t.Fatalf("the first call: %d", resp.StatusCode)
	}
	if resp, _ := u.harnessCall("/v1/chat/completions", `{"model":"qwen/qwen3-coder-next","stream":true}`); resp.StatusCode != http.StatusPaymentRequired {
		t.Errorf("after an unmetered call: %d, want 402", resp.StatusCode)
	}
}

// Codex's WebSocket: each response the server streams on it is metered from its terminal event, a
// response.create asking for background work closes the socket before it goes, and once the cap is
// reached the socket is closed and the next upgrade refused. The proxy offers the server no
// compression on it.
func TestHarnessMeterWebSocket(t *testing.T) {
	var offered string
	var creates []string
	var mu sync.Mutex
	server := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		offered = r.Header.Get("Sec-WebSocket-Extensions")
		mu.Unlock()
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		for {
			_, msg, err := readWSMessage(brw.Reader)
			if err != nil {
				return
			}
			mu.Lock()
			creates = append(creates, string(msg))
			id := fmt.Sprintf("resp_%d", len(creates)) // each response's own ID, as the API gives
			mu.Unlock()
			brw.Write(wsFrame(true, 0x1, []byte(`{"type":"response.created","response":{"id":"`+id+`","status":"in_progress","usage":null}}`), false))
			brw.Write(wsFrame(true, 0x1, []byte(`{"type":"response.output_text.delta","delta":"hi"}`), false))
			brw.Write(wsFrame(true, 0x1, []byte(`{"type":"response.completed","response":{"id":"`+id+`","model":"gpt-6.2-sol","status":"completed","output":[],"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":0},"output_tokens":1000}}}`), false))
			brw.Flush()
		}
	}
	e := meterEnv(t, 0.05, server) // each response $0.014
	dial := func() (io.ReadWriteCloser, *bufio.Reader, int) {
		req, _ := http.NewRequest("GET", "https://api.model.test/v1/responses", nil)
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Sec-WebSocket-Extensions", "permessage-deflate; client_max_window_bits")
		req.Header.Set("Authorization", "Bearer "+phHKey)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 101 {
			return nil, nil, resp.StatusCode
		}
		rw := resp.Body.(io.ReadWriteCloser)
		return rw, bufio.NewReader(rw), 101
	}
	create := func(rw io.ReadWriteCloser, br *bufio.Reader, body string) bool {
		rw.Write(wsFrame(true, 0x1, []byte(body), true))
		for {
			_, msg, err := readWSMessage(br)
			if err != nil {
				return false
			}
			if strings.Contains(string(msg), "response.completed") {
				return true
			}
		}
	}
	rw, br, status := dial()
	if status != 101 {
		t.Fatalf("upgrade: %d", status)
	}
	if !create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol","input":[]}`) || !create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol"}`) {
		t.Fatal("a response didn't complete")
	}
	if hs := e.harnessSpend(); hs.Calls != 2 || !near(hs.USD, 0.028) {
		t.Errorf("two responses: %+v", hs)
	}
	if create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol","background":true}`) {
		t.Error("a background response went")
	}
	rw.Close()
	rw, br, _ = dial()
	if !create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol"}`) || !create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol"}`) {
		t.Fatal("a response under the cap didn't complete")
	}
	// $0.056 now: the socket closes, and the next upgrade is refused.
	if create(rw, br, `{"type":"response.create","model":"gpt-6.2-sol"}`) {
		t.Error("a response past the cap went")
	}
	if _, _, status := dial(); status != http.StatusPaymentRequired {
		t.Errorf("an upgrade past the cap: %d, want 402", status)
	}
	// A binary message, or a create asking for a premium tier or (under a cap) naming a model the
	// table doesn't price, closes the socket before it goes.
	e = meterEnv(t, 10, server)
	for _, msg := range [][]byte{
		wsFrame(true, 0x2, []byte(`{"type":"response.create","model":"gpt-6.2-sol"}`), true),
		wsFrame(true, 0x1, []byte(`{"type":"response.create","model":"gpt-6.2-sol","service_tier":"priority"}`), true),
		wsFrame(true, 0x1, []byte(`{"type":"response.create","model":"gpt-9-unknown"}`), true),
	} {
		rw, br, status = dial()
		if status != 101 {
			t.Fatalf("upgrade: %d", status)
		}
		rw.Write(msg)
		if _, _, err := readWSMessage(br); err == nil {
			t.Errorf("the server answered %q", msg)
		}
		rw.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if n := len(creates); n != 4 {
		t.Errorf("the server got %d creates, want the 4 before", n)
	}
	if hs := e.harnessSpend(); hs.Refused != 0 {
		t.Errorf("refusals counted as the cap's: %+v", hs)
	}
	if offered != "" {
		t.Errorf("the proxy offered the server %q", offered)
	}
	for _, c := range creates {
		if strings.Contains(c, "background") {
			t.Errorf("the server got %s", c)
		}
	}
}

// Under a cap, a call naming a model the table doesn't price is refused before it goes (its spend
// couldn't be held to the cap), and so is one asking for a premium tier, cap or not; neither is
// counted as the cap's refusal. Without a cap the unknown model goes, priced at the table's
// highest rates.
func TestHarnessMeterRefusesWhatItCantPrice(t *testing.T) {
	answer := func(w http.ResponseWriter, r *http.Request) { fixture(t, w, "anthropic.json") }
	e := meterEnv(t, 5, answer)
	for body, want := range map[string]int{
		`{"model":"claude-haiku-5-5"}`:                           200,
		`{"model":"claude-haiku-5-5-20261001"}`:                  200,
		`{"model":"claude-opus-3"}`:                              403,
		`{"messages":[]}`:                                        403,
		`{"model":"claude-haiku-5-5","service_tier":"priority"}`: 403,
		`{"model":"claude-haiku-5-5","service_tier":"auto"}`:     200,
		`{"model":"claude-haiku-5-5","speed":"fast"}`:            403,
	} {
		if resp, _ := e.harnessCall("/v1/messages", body); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", body, resp.StatusCode, want)
		}
	}
	if hs := e.harnessSpend(); hs.Refused != 0 || hs.Calls != 3 {
		t.Errorf("spend %+v", hs)
	}
	u := meterEnv(t, 0, answer)
	if resp, _ := u.harnessCall("/v1/messages", `{"model":"claude-opus-3"}`); resp.StatusCode != 200 {
		t.Errorf("an unknown model without a cap: %d", resp.StatusCode)
	}
	if resp, _ := u.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5","service_tier":"priority"}`); resp.StatusCode != 403 {
		t.Errorf("a premium tier without a cap: %d", resp.StatusCode)
	}
}

// A metered call still going when the proxy shuts down is counted unmetered, and the count is
// written a last time.
func TestHarnessMeterDrain(t *testing.T) {
	dir := t.TempDir()
	m := newHarnessMeter(Config{OutDir: dir, Harness: &HarnessKey{CapUSD: 1}})
	m.begin()
	m.begin()
	m.end()
	m.drain(20 * time.Millisecond)
	b, err := os.ReadFile(filepath.Join(dir, HarnessSpendFile))
	var hs HarnessSpend
	if err == nil {
		err = json.Unmarshal(b, &hs)
	}
	if err != nil || hs.Unmetered != 1 {
		t.Errorf("after the drain: %+v, %v", hs, err)
	}
	// A call that ends after the drain was counted there: it changes nothing.
	m.count(usage{model: "m", tokens: price.Tokens{Input: 1000}}, true)
	m.end()
	if m.spend.Calls != 0 || m.spend.Unmetered != 1 || m.active != 0 {
		t.Errorf("after a late end: %+v, active %d", m.spend, m.active)
	}
}

// A provider's failure answered with a 2xx and no usage bills nothing, and isn't unmetered: a
// failed response object, an error object.
func TestHarnessMeterFailureIsFree(t *testing.T) {
	for _, c := range []struct{ kind, body string }{
		{MeterOpenAIResponses, `{"object":"response","status":"failed","error":{"code":"server_error"},"usage":null}`},
		{MeterOpenAIResponses, `{"error":{"message":"overloaded"}}`},
		{MeterAnthropic, `{"type":"error","error":{"type":"overloaded_error"}}`},
		{MeterAnthropic, `{"error":{"type":"overloaded_error"}}`},
	} {
		cm := newCallMeter(c.kind, "m", 0, "application/json", "")
		cm.Write([]byte(c.body))
		cm.eof = true
		if u, ok := cm.result(); !ok || !u.free {
			t.Errorf("%s %s: metered %v, free %v", c.kind, c.body, ok, u.free)
		}
	}
}

// S2-SA4-16: a metered call's body the proxy can't read for its tier and model (a field named
// twice, which servers read differently) is refused before it goes, cap or not.
func TestHarnessMeterUnreadableBodyRefused(t *testing.T) {
	var mu sync.Mutex
	sent := 0
	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
		fixture(t, w, "anthropic.json")
	})
	for _, body := range []string{
		`{"model":"claude-haiku-5-5","speed":"fast","speed":"fast"}`,
		`{"model":"claude-haiku-5-5","speed":"standard","Speed":"fast"}`,
		`[{"model":"claude-haiku-5-5"}]`,
		`{"model":"claude-haiku-5-5"`,
	} {
		resp, _ := e.harnessCall("/v1/messages", body)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", body, resp.StatusCode)
		}
	}
	if resp, _ := e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5"}`); resp.StatusCode != 200 {
		t.Errorf("a readable call: %d", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if sent != 1 {
		t.Errorf("the provider got %d calls, want 1", sent)
	}
	for _, l := range e.lines(5)[:4] {
		if l.Request.Refused != rec.RefusedHarnessCall {
			t.Errorf("refused %q", l.Request.Refused)
		}
	}
}

// S2-SA4-18: an answer whose "error" is null is no failure: a Chat Completions stream or Gemini
// answer with "error": null and no usage is unmetered, not free.
func TestHarnessMeterNullErrorIsNoFailure(t *testing.T) {
	for _, c := range []struct{ kind, ct, body string }{
		{MeterOpenAIChat, "text/event-stream", "data: {\"model\":\"qwen/qwen3-coder-next\",\"error\":null,\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"},
		{MeterOpenAIChat, "application/json", `{"model":"qwen/qwen3-coder-next","error":null,"choices":[]}`},
		{MeterGemini, "application/json", `{"error":null,"candidates":[{"finishReason":"STOP"}]}`},
	} {
		cm := newCallMeter(c.kind, "m", 0, c.ct, "")
		cm.Write([]byte(c.body))
		cm.eof = true
		if u, ok := cm.result(); ok || u.free {
			t.Errorf("%s %s: metered %v, free %v; want unmetered", c.kind, c.body, ok, u.free)
		}
	}
}

// S2-SA4-4: a metered call is unmetered when the provider had its whole request and no answer
// came (the connection reset), whatever the error; one refused with a 429 that the client gave up
// on while the proxy held it billed nothing, and doesn't close the cap.
func TestHarnessMeterUnansweredCall(t *testing.T) {
	e := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		panic(http.ErrAbortHandler) // the connection breaks after the whole request came
	})
	e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5"}`)
	if hs := e.harnessSpend(); hs.Unmetered != 1 {
		t.Errorf("a call sent and never answered: %+v, want unmetered", hs)
	}

	cfg := meterConfig(10)
	cfg.ProviderHosts = []string{"api.model.test"}
	var count sync.Mutex
	n := 0
	p := newEnv(t, cfg, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		count.Lock()
		n++
		count.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)
	}})
	p.p.provider.base, p.p.provider.max, p.p.provider.window = 10*time.Second, 10*time.Second, time.Minute
	// The client gives up once the proxy holds the call (its first wait's line is written), never on
	// a clock: a slow runner's 429 can come back after a fixed timeout, and the call then reads as
	// sent and never answered.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer cancel()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if b, err := os.ReadFile(filepath.Join(p.dir, ProviderWaitsFile)); err == nil && bytes.Contains(b, []byte(`"wait_ms"`)) {
				return
			}
		}
	}()
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://api.model.test/v1/messages", strings.NewReader(`{"model":"claude-haiku-5-5"}`))
	req.Header.Set("X-Api-Key", phHKey)
	if _, err := p.client.Do(req); err == nil {
		t.Fatal("the held call answered")
	}
	p.lines(1) // its line is written once upstreamError has run
	if hs := p.p.hm.snapshot(); hs.Unmetered != 0 || p.p.hm.closed() {
		t.Errorf("a call refused with a 429 and given up on: %+v (closed %v)", hs, p.p.hm.closed())
	}
}
