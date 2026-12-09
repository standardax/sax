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
	"github.com/standardax/sax/internal/verdict"
)

// A host-scoped format redacts on its host only, in what the proxy recorded as much as at the proxy: the save pass
// over record.json and requests.jsonl, which has no exchange's host, leaves another host's match as the proxy did,
// while free text (a transcript, a file) still loses it.
func TestHostScopedFormatAtSave(t *testing.T) {
	hk := "hk_" + strings.Repeat("Ab3Cd5", 4)
	r := secretRun(t)
	r.store.builtins = true
	r.store.formats = detect.Config{Formats: []detect.Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.vendor.test"}}}
	body := []byte(`{"note":"` + hk + `"}`)
	req := rec.Request{Method: "GET", URL: "https://uploads.vendor.test/u", Status: 200, RespBody: body}
	r.rec.Requests = []rec.Request{req}
	if _, err := r.save(r.runDir, verdict.Run{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r.runDir, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back rec.Record
	if err := json.Unmarshal(b, &back); err != nil || len(back.Requests) != 1 {
		t.Fatalf("record.json: %v", err)
	}
	if got := string(back.Requests[0].RespBody); got != string(body) {
		t.Errorf("record.json: another host's body %s", got)
	}

	line, _ := json.Marshal(proxy.Line{Request: req})
	p := filepath.Join(r.runDir, "proxy", "out", "requests.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	r.redactLater(r.redactor(), func(p string, err error) { t.Errorf("%s: %v", p, err) })
	got, _ := os.ReadFile(p)
	var l proxy.Line
	if err := json.Unmarshal(got, &l); err != nil || string(l.Request.RespBody) != string(body) {
		t.Errorf("requests.jsonl: another host's body %s (%v)", l.Request.RespBody, err)
	}

	if got := r.redactor().String("curl -d s=" + hk); got != "curl -d s=[redacted format/hook-secret]" {
		t.Errorf("free text: %q", got)
	}
}
