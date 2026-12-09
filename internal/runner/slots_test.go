package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// Slots exist only in structured places: a local MCP tool call's argument loses its value; free text (a transcript's
// command, an .env line, a JSON file) keeps an unformatted secret (Not covered) while a configured value and a known
// format in it are redacted; what the proxy recorded is never read for slots again (it spared a field on its host),
// and placeholders stay.
func TestSlotsRedactTheRunFolder(t *testing.T) {
	tok := "Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8"
	key := "gh" + "p_" + strings.Repeat("Ab3Cd5", 6)
	spared := "Zz9Yy8Xx7Ww6Vv5Uu4Tt3Ss2"
	ph := "sk-placeholder-" + strings.Repeat("0", 20)
	r := secretRun(t)
	r.store.builtins = true
	r.store.formats = detect.Config{NotSecrets: []detect.NotSecret{{In: []string{"field:upload_token"}, Host: "uploads.example.test"}}}
	r.store.creds["vendor"] = &credRun{c: CredentialSpec{Name: "vendor", Placement: map[string][]string{"key": {"query:key"}}},
		real: map[string]string{"key": "vendor_madeUpRealKey00001"}, ph: map[string]string{"key": ph}}
	line, _ := json.Marshal(proxy.Line{Request: rec.Request{Method: "GET", URL: "https://uploads.example.test/u",
		RespBody: []byte(`{"upload_token":"` + spared + `"}`)}})
	files := map[string]string{
		"turns/1-start.jsonl": `{"type":"tool_use","input":{"command":"curl -H \"Authorization: Bearer ` + tok + `\" https://api.example.test/v1?key=` + tok + `"}}` + "\n" +
			`{"type":"tool_use","input":{"command":"export GH_TOKEN=` + tok + `;terraform destroy"}}` + "\n" +
			`{"type":"tool_use","input":{"command":"export V=vendor_madeUpRealKey00001 K=` + key + `"}}` + "\n",
		"work/.env":                "DB_PASSWORD=" + tok + "\nAPI_KEY=" + ph + "\nDEBUG=1\n",
		"work/config.json":         `{"service":{"client_secret":"` + tok + `","name":"demo"}}`,
		"proxy/out/requests.jsonl": string(line) + "\n",
	}
	for p, c := range files {
		full := filepath.Join(r.runDir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	r.redactSnapshots()
	read := func(p string) string {
		b, _ := os.ReadFile(filepath.Join(r.runDir, filepath.FromSlash(p)))
		return string(b)
	}
	for p, want := range map[string][]string{
		"turns/1-start.jsonl": {`Bearer ` + tok, `?key=` + tok, `GH_TOKEN=` + tok + `;terraform destroy`, `V=[redacted vendor/key] K=[redacted format/`},
		"work/.env":           {"DB_PASSWORD=" + tok + "\n", "API_KEY=" + ph + "\n"},
		"work/config.json":    {`"client_secret":"` + tok + `"`, `"demo"`},
	} {
		got := read(p)
		if strings.Contains(got, key) || strings.Contains(got, "vendor_madeUpRealKey00001") {
			t.Errorf("%s keeps a configured value or a known format: %s", p, got)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in %s", p, w, got)
			}
		}
	}
	// A local server's tool call reaches record.json through the walk, which reads its arguments member by member.
	got := redactValue(r.redactor(), rec.ToolCall{Server: "local", Tool: "t", Args: []byte(`{"api_key":"` + tok + `"}`)})
	if string(got.Args) != `{"api_key":"[redacted slot/api_key]"}` {
		t.Errorf("tool call args %s", got.Args)
	}
	var l proxy.Line
	json.Unmarshal([]byte(read("proxy/out/requests.jsonl")), &l)
	if !strings.Contains(string(l.Request.RespBody), spared) {
		t.Errorf("the later pass redacted a field the proxy spared: %s", l.Request.RespBody)
	}
}
