package proxy

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// stageEnv is a proxy that stamps stages (Config.StampStage) from the host's file.
func stageEnv(t *testing.T) (*testEnv, func(HostSpend), string) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, HostSpendFile: host, StampStage: true})
	return newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo}), write, host
}

func stages(t *testing.T, ls []Line, want ...string) {
	t.Helper()
	for i, l := range ls {
		if i < len(want) && l.Request.Stage != want[i] {
			t.Errorf("line %d (%s %s): stage %q, want %q", i, l.Request.Method, l.Request.URL, l.Request.Stage, want[i])
		}
	}
}

// Each of the agent's container's requests is stamped with the stage its connection was accepted
// in: the session's before the host names a grading command, the command's on a connection opened
// after it did. A connection the session opened (kept alive, a tunnel) stays the session's, however
// late a request on it arrives.
func TestStageStamped(t *testing.T) {
	e, write, _ := stageEnv(t)
	get := func() { e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey) }
	get() // no file yet: the session's; its tunnel kept alive
	write(HostSpend{Grade: "tests"})
	get() // the session's tunnel: still the session's
	e.client.CloseIdleConnections()
	get() // a connection of the command's
	write(HostSpend{Grade: "lint"})
	e.client.CloseIdleConnections()
	get()
	stages(t, e.lines(4), rec.StageSession, rec.StageSession, rec.StageGradePrefix+"tests", rec.StageGradePrefix+"lint")
}

// The host's file unreadable once it was seen: the stage is unknown (the runner places such a
// request as one with no stamp), never the last one read.
func TestStageUnreadableFile(t *testing.T) {
	e, write, host := stageEnv(t)
	write(HostSpend{Grade: "tests"})
	if err := os.WriteFile(host, []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.client.CloseIdleConnections()
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	stages(t, e.lines(1), rec.StageUnknown)
}

// Without StampStage nothing is stamped; StampStage needs the host's file.
func TestStageNeedsTheConfig(t *testing.T) {
	e, write := exerciseEnvNoStage(t)
	write(HostSpend{Grade: "tests"})
	e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey)
	stages(t, e.lines(1), "")
	if err := (&Config{OutDir: t.TempDir(), StampStage: true}).Validate(); err == nil {
		t.Error("stamp_stage without host_spend_file validated")
	}
}

func exerciseEnvNoStage(t *testing.T) (*testEnv, func(HostSpend)) {
	e, write, _ := exerciseEnv(t, false)
	return e, write
}
