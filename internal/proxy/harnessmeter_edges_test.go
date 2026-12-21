package proxy

import (
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A closed harness key (a suite's budget with nothing left) refuses every metered call, the
// first included, and never sends one (a 1e-12 cap sent the first).
func TestHarnessClosedCapRefusesTheFirstCall(t *testing.T) {
	var mu sync.Mutex
	n := 0
	cfg := meterConfig(0)
	cfg.Harness.Closed = true
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		mu.Lock()
		n++
		mu.Unlock()
		fixture(t, w, "anthropic.json")
	}})
	for i := 0; i < 2; i++ {
		if resp, _ := e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5"}`); resp.StatusCode != http.StatusPaymentRequired {
			t.Errorf("call %d: %d, want 402", i, resp.StatusCode)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 0 {
		t.Errorf("the provider got %d calls, want none", n)
	}
	if hs := e.harnessSpend(); hs.Refused != 2 {
		t.Errorf("refused %d, want 2", hs.Refused)
	}
}

// Anthropic's inference_geo other than global is a premium tier, refused; global
// isn't.
func TestHarnessInferenceGeoRefused(t *testing.T) {
	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		fixture(t, w, "anthropic.json")
	})
	for body, want := range map[string]int{
		`{"model":"claude-haiku-5-5","inference_geo":"us"}`:     403,
		`{"model":"claude-haiku-5-5","inference_geo":["us"]}`:   403,
		`{"model":"claude-haiku-5-5","inference_geo":"global"}`: 200,
		`{"model":"claude-haiku-5-5","inference_geo":null}`:     200,
	} {
		if resp, _ := e.harnessCall("/v1/messages", body); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", body, resp.StatusCode, want)
		}
	}
}

// An answer naming a model the table lacks is priced at the table's highest rates and counted
// unpriced, never at the requested model's rate; one naming none is priced as the
// request's model.
func TestHarnessAnswerModelUnpriced(t *testing.T) {
	answer := `{"type":"message","model":"claude-new-9","usage":{"input_tokens":1000000,"output_tokens":0}}`
	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	})
	e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5"}`)
	hs := e.harnessSpend()
	if hs.Unpriced != 1 || !near(hs.USD, 3) {
		t.Errorf("an unpriced answer model: %+v, want unpriced 1 at the ceiling's $3", hs)
	}
	answer = `{"type":"message","usage":{"input_tokens":1000000,"output_tokens":0}}`
	e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5"}`)
	if hs2 := e.harnessSpend(); hs2.Unpriced != 1 || hs2.Calls != 2 || !near(hs2.USD-hs.USD, meterPrices["claude-haiku-5-5"].Input) {
		t.Errorf("an answer naming no model: %+v, want it priced as the request's", hs2)
	}
}

// A stream the provider began and then ended in an error before reporting any usage is unmetered
// (what was read still counted), never free (one that reported usage is priced as a partial
// answer: TestHarnessPartialAnswerPriced): a Responses stream after response.created, a Chat
// Completions or Gemini stream after a chunk. An error before anything began bills nothing.
func TestHarnessStartedThenErrorUnmetered(t *testing.T) {
	for _, c := range []struct {
		name, path, body, stream string
		unmetered                int
	}{
		{"responses started", "/v1/responses", `{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`,
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"rx\"}}\n\nevent: error\ndata: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", 1},
		{"responses before start", "/v1/responses", `{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`,
			"event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\"}\n\n", 0},
		{"anthropic started, its usage reported: partial", "/v1/messages", `{"model":"claude-haiku-5-5","stream":true}`,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", -1},
		{"responses error, then its failed response with usage", "/v1/responses", `{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`,
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"rx\"}}\n\nevent: error\ndata: {\"type\":\"error\"}\n\nevent: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"rx\",\"status\":\"failed\",\"model\":\"gpt-6.2-sol\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n", -1},
		{"chat started", "/v1/chat/completions", `{"model":"gpt-6.2-sol","stream":true}`,
			"data: {\"model\":\"gpt-6.2-sol\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"error\":null}\n\ndata: {\"error\":{\"message\":\"x\"}}\n\n", 1},
		{"gemini started", "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{"contents":[]}`,
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n\ndata: {\"error\":{\"code\":500}}\n\n", 1},
		{"anthropic before start", "/v1/messages", `{"model":"claude-haiku-5-5","stream":true}`,
			"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", 0},
	} {
		stream := c.stream
		e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, stream)
		})
		e.harnessCall(c.path, c.body)
		calls := 0
		if c.unmetered < 0 { // metered from the response's own usage
			c.unmetered, calls = 0, 1
		}
		if hs := e.harnessSpend(); hs.Unmetered != c.unmetered || hs.Calls != calls {
			t.Errorf("%s: %+v, want unmetered %d and %d metered calls", c.name, hs, c.unmetered, calls)
		}
	}
}

// A response the provider reports with a provider-side tool the harness isn't allowed is never
// seen, so no request may continue it: on the socket, where its message is withheld
// and the socket closes, and over HTTP, where the tool is counted refused.
func TestHarnessBackstopNeverSeen(t *testing.T) {
	hm := socketMeter(t, 0)
	rwc := &socketRWC{}
	s := newHarnessSocket(hm, MeterOpenAIResponses, rwc)
	s.Write(clientMsg(wsCreate))
	rwc.serve(`{"type":"response.created","response":{"id":"r2","tools":[{"type":"web_search"}]}}`,
		`{"type":"response.completed","response":{"id":"r2","model":"gpt-6.2-sol","status":"completed","tools":[{"type":"web_search"}],"usage":{"input_tokens":1,"output_tokens":1}}}`)
	buf := make([]byte, 64<<10)
	if n, err := s.Read(buf); n != 0 || err == nil {
		t.Errorf("the reporting message reached the client: %d bytes, %v", n, err)
	}
	if hm.seenResponse("r2") {
		t.Error("a tainted response is seen")
	}
	s2 := newHarnessSocket(hm, MeterOpenAIResponses, &socketRWC{})
	if _, _, reason, tool := s2.checkMessage([]byte(`{"type":"response.create","model":"gpt-6.2-sol","previous_response_id":"r2"}`)); reason == "" || tool != "openai:unseen_previous_response" {
		t.Errorf("continuing a tainted response: %q %q", reason, tool)
	}

	e := meterEnv(t, 0, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"rh\",\"tools\":[{\"type\":\"code_interpreter\"}]}}\n\n"+
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"rh\",\"model\":\"gpt-6.2-sol\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
	})
	e.harnessCall("/v1/responses", `{"model":"gpt-6.2-sol","stream":true,"input":"hi"}`)
	if e.p.hm.seenResponse("rh") {
		t.Error("HTTP: a tainted response is seen")
	}
	if hs := e.harnessSpend(); hs.RefusedTools["openai:code_interpreter"] != 1 || hs.Calls != 1 {
		t.Errorf("HTTP backstop: %+v", hs)
	}
	if resp, _ := e.harnessCall("/v1/responses", `{"model":"gpt-6.2-sol","previous_response_id":"rh","input":"hi"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("continuing a tainted response over HTTP: %d, want 403", resp.StatusCode)
	}
}

// A metered harness socket refuses a create once the key is off, and Shutdown closes
// an open one before the meter drains, counting its pending create unmetered.
func TestHarnessSocketKeyOffAndShutdown(t *testing.T) {
	hm := socketMeter(t, 0)
	on := true
	s := newHarnessSocket(hm, MeterOpenAIResponses, &socketRWC{})
	s.keyOn = func() bool { return on }
	if _, err := s.Write(clientMsg(wsCreate)); err != nil {
		t.Fatal(err)
	}
	on = false
	if _, err := s.Write(clientMsg(wsCreate)); err == nil {
		t.Error("a create went with the key off")
	}
	if hs := hm.snapshot(); hs.SocketRefused[rec.HarnessRefusedKeyOff] != 1 {
		t.Errorf("key off: %+v", hs)
	}

	e := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) {})
	open := e.p.openHarnessSocket(MeterOpenAIResponses, &socketRWC{})
	if _, err := open.Write(clientMsg(wsCreate)); err != nil {
		t.Fatal(err)
	}
	e.p.closeSockets()
	if hs := e.p.hm.snapshot(); hs.Unmetered != 1 {
		t.Errorf("an open socket's pending create at shutdown: %+v, want unmetered 1", hs)
	}
	e.p.wsMu.Lock()
	left := len(e.p.harnessSockets)
	e.p.wsMu.Unlock()
	if left != 0 {
		t.Errorf("%d harness sockets still registered", left)
	}
}
