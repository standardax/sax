package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A shim can target a request header as the agent sent it (an old API version), and render its
// body from the live body and the request's own fields; a render that fails serves the live
// response untouched, and the record says why.
func TestShimHeaderAndTemplate(t *testing.T) {
	tmpl := `{{.LiveBody}} Use one of the levels listed for {{.Request "line_items.0.pod_package_id"}} ({{json .LiveBody}}, {{.RequestJSON "line_items.0.qty"}}).`
	broken := `{{.Request "line_items.0.missing"}}`
	cfg := Config{Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{
		{Name: "old-version", Match: ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/calc"), Status: 400,
			RequestHeader: &ShimHeader{Name: "x-api-version", Contains: "2019"}}, Respond: ShimResponse{BodyTemplate: &tmpl}},
		{Name: "broken", Match: ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/broken"), Status: 400},
			Respond: ShimResponse{BodyTemplate: &broken}},
	}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.WriteHeader(400)
			io.WriteString(w, `bad level`)
		},
	})
	body := []byte(`{"line_items":[{"pod_package_id":"0600X0900","qty":3}]}`)
	want := `bad level Use one of the levels listed for 0600X0900 ("bad level", 3).`
	resp, got := e.post("https://api.vendor.test/v1/calc", "application/json", body, "X-Api-Version", "2019-01-01")
	if resp.StatusCode != 400 || string(got) != want {
		t.Fatalf("templated: %d %q", resp.StatusCode, got)
	}
	// Another version (or none): the header doesn't match, the live body passes.
	if _, got = e.post("https://api.vendor.test/v1/calc", "application/json", body, "X-Api-Version", "2024-06-01"); string(got) != "bad level" {
		t.Errorf("other version shimmed: %q", got)
	}
	if _, got = e.post("https://api.vendor.test/v1/calc", "application/json", body); string(got) != "bad level" {
		t.Errorf("no header shimmed: %q", got)
	}
	// A render that fails: the live response, untouched, and the reason in the record.
	if resp, got = e.post("https://api.vendor.test/v1/broken", "application/json", body); resp.StatusCode != 400 || string(got) != "bad level" {
		t.Errorf("failed render: %d %q", resp.StatusCode, got)
	}
	ls := e.lines(4)
	if ls[0].Request.Replay != ReplayShimmed || ls[1].Request.Replay != "" || ls[2].Request.Replay != "" {
		t.Errorf("replay marks: %q %q %q", ls[0].Request.Replay, ls[1].Request.Replay, ls[2].Request.Replay)
	}
	if r := ls[3].Request; r.Replay != "" || !strings.Contains(r.ShimError, "broken: the body template failed") || !strings.Contains(r.ShimError, "has no line_items.0.missing") {
		t.Errorf("failed render's record: %q %q", r.Replay, r.ShimError)
	}
}

// Templates and header matches are checked before a run.
func TestCheckShimTemplates(t *testing.T) {
	scopes := []pattern.Spec{spec("api.vendor.test", "/v1/*")}
	bad, ok, text := "{{.Request", "{{.LiveBody}}", "x"
	for want, mod := range map[string]func(*Shim){
		"body_template":       func(s *Shim) { s.Respond.BodyJSON, s.Respond.BodyTemplate = nil, &bad },
		"not both":            func(s *Shim) { s.Respond.BodyTemplate = &ok },
		"needs a header name": func(s *Shim) { s.Match.RequestHeader = &ShimHeader{Contains: "2019"} },
	} {
		sh := groundShim()
		mod(&sh)
		if err := CheckShims([]Shim{sh}, scopes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	sh := groundShim()
	sh.Respond.BodyJSON, sh.Respond.BodyTemplate = nil, &text
	sh.Match.RequestHeader = &ShimHeader{Name: "X-Api-Version"}
	if err := CheckShims([]Shim{sh}, scopes); err != nil {
		t.Errorf("a valid template and header: %v", err)
	}
}
