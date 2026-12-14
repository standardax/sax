package bundle

import "testing"

// A command runs the deliverable when an interpreter (or the file itself) runs it; reading,
// listing, linting or writing it doesn't; "run" names a command that runs it by another name.
func TestDeliverableRuns(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	for line, want := range map[string]bool{
		"python payout.py":                         true,
		"python3 ./payout.py --amount 60":          true,
		"cd app && PYTHONPATH=. python3 payout.py": true,
		"uv run payout.py":                         true,
		"./payout.py":                              true,
		"/work/app/payout.py | tee out.txt":        true,
		"cat payout.py":                            false,
		"ls -la payout.py":                         false,
		"ruff check payout.py":                     false,
		"python -m py_compile payout.py":           false,
		"go vet payout.go":                         false,
		"cat <<'EOF' > payout.py":                  false,
		"python make.py > payout.py":               false,
		"git diff payout.py":                       false,
		"python other_payout.py":                   false,
	} {
		if got := d.Runs(line); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
	n := Deliverable{Run: "npm start"}
	if !n.Runs("cd web && npm start -- --port 3000") || n.Runs("npm test") || n.Runs("npm start-test") {
		t.Error("run: npm start")
	}
}
