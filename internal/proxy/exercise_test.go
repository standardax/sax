package proxy

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// While the host's file names an exercise phase, the agent's container's requests are the
// exercised app's: recorded with Source "exercise" and that phase, on the proxy's clock. Before
// and after, they're the agent's as ever.
func TestExerciseStamped(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host-spend.json")
	write := func(h HostSpend) {
		b, _ := json.Marshal(h)
		if err := os.WriteFile(host, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := viaJSON(t, Config{Credentials: []Credential{placedCred("header:Authorization")}, HostSpendFile: host})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo})
	get := func() { e.get("https://api.vendor.test/v1/items", "Authorization", "Bearer "+phKey) }
	get()
	write(HostSpend{Exercise: "startup"})
	get()
	write(HostSpend{Exercise: "request:portal", Grading: true})
	get()
	write(HostSpend{Grading: true})
	get()
	ls := e.lines(4)
	want := [][2]string{{"", ""}, {ExerciseSource, "startup"}, {ExerciseSource, "request:portal"}, {"", ""}}
	for i, l := range ls {
		if got := [2]string{l.Request.Source, l.Request.Phase}; got != want[i] {
			t.Errorf("line %d: source and phase %q, want %q", i, got, want[i])
		}
	}
}
