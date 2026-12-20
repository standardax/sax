package checkconfig

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// withReady is the example vendor.json with refusals on its credential and ready on its task, as
// JSON fragments (nil leaves the field out).
func withReady(t *testing.T, refusals, ready string) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(example(t), &m); err != nil {
		t.Fatal(err)
	}
	if refusals != "" {
		var v any
		if err := json.Unmarshal([]byte(refusals), &v); err != nil {
			t.Fatal(err)
		}
		m["credential"].(map[string]any)["refusals"] = v
	}
	if ready != "" {
		m["tasks"].([]any)[0].(map[string]any)["ready"] = json.RawMessage(ready)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const goodRefusal = `[{"methods": ["GET"], "host": "api.acme.example", "paths": ["/v2/flags"], "status": 404, "body_empty": true,
	"placement": "header:Authorization", "why": "the docs: an unknown key is a 404"}]`

const goodReady = `{"docs": ["https://docs.acme.example/extract"], "request": {"endpoint": "POST /v2/extract", "host": "api.acme.example",
	"auth": "bearer", "fields": ["file"], "client": {"sdk": ["acme-extract-node/"]}}, "sdk": ["@acme/extract"], "discovery": ["GET /v2/me"]}`

// credential.refusals and tasks[].ready decode, validate, round-trip through encoding/json, and
// reach Task.ReadyExpect; ready false opts out.
func TestReadyDecode(t *testing.T) {
	c, err := Decode(withReady(t, goodRefusal, goodReady))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if len(c.Credential.Refusals) != 1 || c.Credential.Refusals[0].Status != 404 {
		t.Errorf("refusals %+v", c.Credential.Refusals)
	}
	e := c.Tasks[0].ReadyExpect()
	if e == nil || e.Request.Endpoints[0] != "POST /v2/extract" || e.Request.Client.SDK[0] != "acme-extract-node/" {
		t.Fatalf("ready %+v", e)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(b)
	if err != nil || !slices.Equal(back.Tasks[0].ReadyExpect().Docs, e.Docs) || len(back.Credential.Refusals) != 1 {
		t.Errorf("round trip: %v", err)
	}
	off, err := Decode(withReady(t, "", "false"))
	if err != nil || off.Tasks[0].Ready == nil || !off.Tasks[0].Ready.Off || off.Tasks[0].ReadyExpect() != nil {
		t.Fatalf("ready false: %v %+v", err, off.Tasks[0].Ready)
	}
	if err := off.Validate(); err != nil {
		t.Errorf("ready false: %v", err)
	}
	if b, _ := json.Marshal(off.Tasks[0]); !strings.Contains(string(b), `"ready":false`) {
		t.Errorf("ready false re-encoded as %s", b)
	}
	none, _ := Decode(example(t))
	if b, _ := json.Marshal(none); strings.Contains(string(b), `"ready"`) || strings.Contains(string(b), `"refusals"`) {
		t.Error("an example without them re-encodes them")
	}
}

// Decoding refuses an unknown key anywhere in ready, ready: true and a malformed endpoint.
func TestReadyDecodeStrict(t *testing.T) {
	for _, r := range []string{`true`, `{"doc": []}`, `{"request": {"endpoints": "POST /x"}}`,
		`{"request": {"client": {"sdk": ["x/"], "ua": "y"}}}`, `{"request": {"endpoint": 1}}`, `"docs"`} {
		if _, err := Decode(withReady(t, "", r)); err == nil {
			t.Errorf("ready %s decoded", r)
		}
	}
	if _, err := Decode(withReady(t, `[{"methods": ["GET"], "hosts": "x"}]`, "")); err == nil {
		t.Error("an unknown key in a refusal decoded")
	}
}

// Validate's problems: each at its field.
func TestReadyValidate(t *testing.T) {
	for _, c := range []struct {
		name, refusals, ready, field, want string
		edit                                 func(*Config)
	}{
		{"refusal off the API's hosts", strings.Replace(goodRefusal, "api.acme.example", "edge.other.example", 1), "", "credential.refusals[0]", "isn't one of the credential's hosts", nil},
		{"refusal 2xx", strings.Replace(goodRefusal, "404", "200", 1), "", "credential.refusals[0]", "isn't a 4xx", nil},
		{"refusal 5xx", strings.Replace(goodRefusal, "404", "503", 1), "", "credential.refusals[0]", "isn't a 4xx", nil},
		{"refusal without why", strings.Replace(goodRefusal, `"the docs: an unknown key is a 404"`, `""`, 1), "", "credential.refusals[0]", "why", nil},
		{"refusal in another placement", strings.Replace(goodRefusal, "header:Authorization", "header:X-Key", 1), "", "credential.refusals[0]", "never takes its key in", nil},
		{"ready {}", "", `{}`, "tasks[0].ready", "declare docs", nil},
		{"ready bad endpoint", "", `{"request": {"endpoint": "/v2/extract"}}`, "tasks[0].ready", "METHOD /path", nil},
		{"ready on an accountless task", "", goodReady, "tasks[0].ready", "has none", func(c *Config) {
			c.Tasks[0].Accountless, c.Accountless = true, &Accountless{}
		}},
		{"ready false on an accountless task", "", `false`, "tasks[0].ready", "has none", func(c *Config) {
			c.Tasks[0].Accountless, c.Accountless = true, &Accountless{}
		}},
	} {
		cfg, err := Decode(withReady(t, c.refusals, c.ready))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.edit != nil {
			c.edit(cfg)
		}
		err = cfg.Validate()
		var ps Problems
		if err != nil {
			ps = err.(Problems)
		}
		if !slices.ContainsFunc(ps, func(p Problem) bool { return p.Field == c.field && strings.Contains(p.Message, c.want) }) {
			t.Errorf("%s: problems %+v, want one at %s naming %q", c.name, ps, c.field, c.want)
		}
	}
}

// ready on a key_optional task is never read: a precheck warning, not a problem Validate refuses.
func TestReadyOnKeyOptionalWarns(t *testing.T) {
	c, err := Decode(withReady(t, "", goodReady))
	if err != nil {
		t.Fatal(err)
	}
	c.Tasks[0].KeyOptional = true
	c.Tasks[0].Outcome = json.RawMessage(`{"checks": [{"require": {"exists": {"output": {}}}}]}`)
	if err := c.Validate(); err != nil && strings.Contains(err.Error(), "ready") {
		t.Errorf("Validate refused it: %v", err)
	}
	ps := c.Precheck(nil, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if !slices.ContainsFunc(ps, func(p Problem) bool { return p.Code == CodeReadyUnread && p.Warning && p.Field == "tasks[0].ready" }) {
		t.Errorf("no warning: %+v", ps)
	}
}
