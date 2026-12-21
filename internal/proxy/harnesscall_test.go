package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// callsTo is a harness key whose calls are POST to each path on host.
func callsTo(host string, paths ...string) *HarnessKey {
	k := &HarnessKey{}
	for _, p := range paths {
		k.Calls = append(k.Calls, HarnessCall{Method: "POST", Host: host, Path: p})
	}
	return k
}

// The harness's real key goes only into its CLI's calls. Anthropic's batches, files, models,
// organizations and other paths, a call's path spelled otherwise (escaped, dot segments, a trailing
// slash, a doubled slash), another method, or a call made as a WebSocket when it isn't one, are
// refused with the neutral 403 when they carry its placeholder, recorded "harness call", and never
// reach the provider; the real key never leaves for them. A request without the placeholder, or one
// outside the key's scope, goes as it came.
func TestHarnessKeyOnlyOnItsCalls(t *testing.T) {
	cfg := Config{
		HarnessHosts: []string{"api.anthropic.test", "telemetry.anthropic.test"},
		Credentials: []Credential{{Name: HarnessCredential, Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.anthropic.test", "/*")}}},
		Harness: &HarnessKey{Calls: []HarnessCall{
			{Method: "POST", Host: "api.anthropic.test", Path: "/v1/messages", Meter: MeterAnthropic},
			{Method: "POST", Host: "api.anthropic.test", Path: "/v1/messages/count_tokens"},
			{Method: "GET", Host: "api.anthropic.test", Path: "/api/claude_cli/bootstrap"},
			{Method: "POST", Host: "api.anthropic.test", Path: "/api/eval/{key}"},
			{Method: "POST", Host: "api.anthropic.test", Path: "/v1beta/models/{model}:generateContent"},
		}},
	}
	var mu sync.Mutex
	var keys []string
	h := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		keys = append(keys, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("X-Api-Key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.anthropic.test": h, "telemetry.anthropic.test": h})
	key := []string{"X-Api-Key", phHKey}
	do := func(method, u string, hdr ...string) int {
		req, _ := http.NewRequest(method, u, strings.NewReader(`{"model":"m"}`))
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, _ := e.do(req)
		return resp.StatusCode
	}
	for _, c := range []struct{ method, url string }{
		{"POST", "https://api.anthropic.test/v1/messages?beta=true"},
		{"POST", "https://api.anthropic.test/v1/messages/count_tokens"},
		{"GET", "https://api.anthropic.test/api/claude_cli/bootstrap?entrypoint=sdk-cli"},
		{"POST", "https://api.anthropic.test/api/eval/sdk-abc"},
		{"POST", "https://api.anthropic.test/v1beta/models/gemini-x:generateContent"},
	} {
		if got := do(c.method, c.url, key...); got != 200 {
			t.Errorf("%s %s: %d, want 200 (one of the calls)", c.method, c.url, got)
		}
	}
	refused := []struct{ method, url string }{
		{"POST", "https://api.anthropic.test/v1/messages/batches"},
		{"GET", "https://api.anthropic.test/v1/messages/batches"},
		{"POST", "https://api.anthropic.test/v1/files"},
		{"GET", "https://api.anthropic.test/v1/models"},
		{"GET", "https://api.anthropic.test/v1/organizations/api_keys"},
		{"POST", "https://api.anthropic.test/v1/fine_tuning/jobs"},
		{"GET", "https://api.anthropic.test/v1/messages"},
		{"PUT", "https://api.anthropic.test/v1/messages"},
		{"POST", "https://api.anthropic.test/v1/messages/"},
		{"POST", "https://api.anthropic.test/v1//messages"},
		{"POST", "https://api.anthropic.test/v1/x/../messages/batches"},
		{"POST", "https://api.anthropic.test/v1/messages/%62atches"},
		{"POST", "https://api.anthropic.test/v1/messages%2Fbatches"},
		{"POST", "https://api.anthropic.test/api/eval"},
		{"POST", "https://api.anthropic.test/api/eval/a/b"},
		{"POST", "https://api.anthropic.test/v1beta/models/a:b:generateContent"},
		{"POST", "https://api.anthropic.test/v1beta/models/a%2Fb:generateContent"},
		{"POST", "https://api.anthropic.test/v1beta/models/:generateContent"},
	}
	for _, c := range refused {
		if got := do(c.method, c.url, key...); got != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", c.method, c.url, got)
		}
	}
	// A call as a WebSocket upgrade it isn't; one whose method a header overrides; one with the
	// egress-policy header (nothing is swapped into those).
	for name, hdr := range map[string][]string{
		"upgraded":        {"Connection", "Upgrade", "Upgrade", "websocket"},
		"method override": {"X-HTTP-Method-Override", "DELETE"},
		"egress policy":   {proxyenv.EgressHeader, proxyenv.EgressPublicOnly},
	} {
		if got := do("POST", "https://api.anthropic.test/v1/messages", append(slices.Clone(key), hdr...)...); got != http.StatusForbidden {
			t.Errorf("a call %s: %d, want 403", name, got)
		}
	}
	// Without the key: as it came (no real value), on the scope or beside it.
	if got := do("POST", "https://api.anthropic.test/v1/messages/batches"); got != 200 {
		t.Errorf("a request without the key: %d", got)
	}
	if got := do("POST", "https://telemetry.anthropic.test/v1/files", key...); got != 200 {
		t.Errorf("the key's placeholder outside its scope: %d", got)
	}
	ls := e.lines(5 + len(refused) + 5)
	for i, l := range ls {
		want := ""
		if i >= 5 && i < 5+len(refused)+3 {
			want = rec.RefusedHarnessCall
		}
		if l.Request.Refused != want && !(strings.Contains(l.Request.URL, "/..") && l.Request.Refused == rec.RefusedPath) { // a dot segment is admission's
			t.Errorf("line %d %s %s: refused %q, want %q", i, l.Request.Method, l.Request.URL, l.Request.Refused, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 7 {
		t.Errorf("the provider saw %d requests, want 7: %q", len(keys), keys)
	}
	for _, k := range keys {
		real := strings.HasSuffix(k, realHKey)
		call := !strings.Contains(k, "batches") && !strings.Contains(k, "/v1/files")
		if real != call {
			t.Errorf("%q: the real key went %v, want %v", k, real, call)
		}
	}
	assertNoSecrets(t, e.dir, realHKey)
}

// A harness credential needs its calls, each a GET or POST with a plain path in its scope and a
// known meter; calls need the credential.
func TestHarnessKeyConfigValidate(t *testing.T) {
	cred := Credential{Name: HarnessCredential, Flow: FlowStatic,
		Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
		Scope: []pattern.Spec{spec("api.model.test", "/*")}}
	ok := HarnessCall{Method: "POST", Host: "api.model.test", Path: "/v1/messages"}
	for name, c := range map[string]Config{
		"no calls":               {Credentials: []Credential{cred}},
		"empty calls":            {Credentials: []Credential{cred}, Harness: &HarnessKey{}},
		"calls, no key":          {Harness: &HarnessKey{Calls: []HarnessCall{ok}}},
		"DELETE":                 {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "DELETE", Host: "api.model.test", Path: "/v1/x"}}}},
		"WebSocket POST":         {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", WebSocket: true}}}},
		"other host":             {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "files.model.test", Path: "/v1/x"}}}},
		"wildcard host":          {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "*.model.test", Path: "/v1/x"}}}},
		"dot segment":            {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/../x"}}}},
		"inner star":             {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/*/x"}}}},
		"trailing star":          {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/*"}}}},
		"mid-segment param":      {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x{id}"}}}},
		"escape":                 {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/%2e"}}}},
		"two models":             {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/{model}/{model}"}}}},
		"unknown meter":          {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", Meter: "tokens"}}}},
		"per-call, no fee":       {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", Meter: MeterPerCall}}}},
		"body on a metered call": {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", Meter: MeterAnthropic, Body: MeterAnthropic}}}},
		"body of no API":         {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", Body: "xml"}}}},
		"per-call body":          {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.model.test", Path: "/v1/x", Body: MeterPerCall}}}},
		"body on a GET":          {Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{{Method: "GET", Host: "api.model.test", Path: "/v1/x", Body: MeterAnthropic}}}},
	} {
		c.OutDir = t.TempDir()
		if err := c.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
	}
	c := Config{OutDir: t.TempDir(), Credentials: []Credential{cred}, Harness: &HarnessKey{Calls: []HarnessCall{ok,
		{Method: "GET", Host: "api.model.test", Path: "/v1/responses", WebSocket: true},
		{Method: "POST", Host: "api.model.test", Path: "/v1beta/models/{model}:generateContent", Meter: MeterGemini},
		{Method: "POST", Host: "api.model.test", Path: "/api/eval/{key}"},
		{Method: "POST", Host: "api.model.test", Path: "/v1/messages/count_tokens", Body: MeterAnthropic},
		{Method: "POST", Host: "api.model.test", Path: "/v1/search", Meter: MeterPerCall, PerCallUSD: 0.025}}}}
	if err := c.Validate(); err != nil {
		t.Errorf("good calls: %v", err)
	}
}

// A phased harness key is used only while the host's file says the session is on: before (Prepare)
// and after (the exercise, Grade; latched, even if the file says on again) its calls are refused,
// recorded "harness key off", and never sent.
func TestHarnessKeyOnlyDuringTheSession(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		HarnessHosts: []string{"api.anthropic.test"},
		Credentials: []Credential{{Name: HarnessCredential, Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.anthropic.test", "/*")}}},
		Harness:       &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.anthropic.test", Path: "/v1/messages"}}, Phased: true},
		HostSpendFile: host,
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.anthropic.test": echo})
	call := func() int {
		resp, _ := e.post("https://api.anthropic.test/v1/messages", "application/json", []byte(`{}`), "X-Api-Key", phHKey)
		return resp.StatusCode
	}
	var got []int
	got = append(got, call()) // no file: before the session
	write(HostSpend{Session: true})
	got = append(got, call()) // the request cap's session isn't the key's
	write(HostSpend{HarnessKey: HarnessKeyOn})
	got = append(got, call(), call())
	write(HostSpend{HarnessKey: HarnessKeyOff})
	got = append(got, call())
	write(HostSpend{HarnessKey: HarnessKeyOn})
	got = append(got, call())
	if want := []int{403, 403, 200, 200, 403, 403}; !equalInts(got, want) {
		t.Fatalf("statuses %v, want %v", got, want)
	}
	for i, l := range e.lines(6) {
		want := rec.RefusedHarnessKeyOff
		if i == 2 || i == 3 {
			want = ""
		}
		if l.Request.Refused != want {
			t.Errorf("line %d: refused %q, want %q", i, l.Request.Refused, want)
		}
	}
	if n := e.upstreamCount(); n != 2 {
		t.Errorf("the provider saw %d calls, want 2", n)
	}
	c := Config{OutDir: t.TempDir(), Credentials: cfg.Credentials, Harness: cfg.Harness}
	if err := c.Validate(); err == nil {
		t.Error("a phased key without a host file validated")
	}
}

// A Responses call that would start background work (OpenAI's background mode keeps spending
// after the run), in any spelling or encoding the proxy reads, or whose body can't be read for it,
// is refused; one without it goes with the real key.
func TestHarnessResponsesBackgroundRefused(t *testing.T) {
	cfg := Config{
		HarnessHosts: []string{"api.openai.test"},
		Credentials: []Credential{{Name: HarnessCredential, Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api.openai.test", "/*")}}},
		Harness: &HarnessKey{Calls: []HarnessCall{{Method: "POST", Host: "api.openai.test", Path: "/v1/responses", Meter: MeterOpenAIResponses}}},
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.openai.test": echo})
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	for _, c := range []struct {
		name, enc string
		body      []byte
		want      int
	}{
		{"plain", "", []byte(`{"model":"m","input":"hi","stream":true}`), 200},
		{"background false", "", []byte(`{"model":"m","background":false}`), 200},
		{"background null", "", []byte(`{"model":"m","background":null}`), 200},
		{"background", "", []byte(`{"model":"m","background":true}`), 403},
		{"Background", "", []byte(`{"model":"m","Background":true}`), 403},
		{"background string", "", []byte(`{"model":"m","background":"true"}`), 403},
		{"twice", "", []byte(`{"model":"m","background":false,"background":true}`), 403},
		{"gzip", "gzip", gz(`{"model":"m","background":true}`), 403},
		{"gzip plain", "gzip", gz(`{"model":"m"}`), 200},
		{"not JSON", "", []byte(`background=true`), 403},
		{"trailing", "", []byte(`{"model":"m"} {"background":true}`), 403},
	} {
		req, _ := http.NewRequest("POST", "https://api.openai.test/v1/responses", bytes.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+phHKey)
		req.Header.Set("Content-Type", "application/json")
		if c.enc != "" {
			req.Header.Set("Content-Encoding", c.enc)
		}
		if resp, _ := e.do(req); resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
}
