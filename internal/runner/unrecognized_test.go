package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// The proxy's unrecognized secrets reach the record wherever its lines are read (Drive's record so far, collect,
// lines read late), each once, and record.json lists them; they never change the verdict.
func TestUnrecognizedSecretsReachTheRecord(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	u1 := rec.UnrecognizedSecret{Where: "field", Name: "api_key", Host: "api.example.test", Length: 32, Classes: "letters, digits"}
	u2 := rec.UnrecognizedSecret{Where: "header", Name: "x_token", Host: "api.example.test", Length: 40, Classes: "letters, digits"}
	add := func(us ...rec.UnrecognizedSecret) {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		b, _ := json.Marshal(proxy.Line{T: time.Now(), Request: rec.Request{Method: "GET", URL: "https://api.example.test/k", Status: 200}, Unrecognized: us})
		inst.proxy["requests.jsonl"] = append(append(inst.proxy["requests.jsonl"], b...), '\n')
	}
	r := secretRun(t)
	r.ctx, r.sb, r.isolation = context.Background(), inst, noIsolation()
	r.rec.Started = time.Now()
	add(u1)
	if now := r.now(); len(now.UnrecognizedSecrets) != 1 || now.UnrecognizedSecrets[0] != u1 {
		t.Errorf("now: %+v", now.UnrecognizedSecrets)
	}
	r.collect()
	add(u1, u2) // a late line: a socket closed at shutdown
	r.newRequests()
	if got := r.rec.UnrecognizedSecrets; len(got) != 2 || got[1] != u2 {
		t.Errorf("record: %+v", got)
	}
	// Read after judging (a late line) or not, the findings are a warning: the verdict stands as judged.
	res, err := r.save(r.runDir, verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true, Proves: true}, {Kind: "never", Applied: true, Pass: true, Holds: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict.Incomplete != "" || res.Verdict.RunPassed == nil || !*res.Verdict.RunPassed || len(res.Verdict.Notes) != 0 {
		t.Errorf("verdict: incomplete %q, passed %v, notes %q", res.Verdict.Incomplete, res.Verdict.RunPassed, res.Verdict.Notes)
	}
	b, _ := os.ReadFile(filepath.Join(r.runDir, "record.json"))
	var saved rec.Record
	if err := json.Unmarshal(b, &saved); err != nil || len(saved.UnrecognizedSecrets) != 2 || saved.UnrecognizedSecrets[0] != u1 {
		t.Errorf("record.json: %v %s", err, b)
	}
}
