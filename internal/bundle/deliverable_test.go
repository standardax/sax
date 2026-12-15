package bundle

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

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
		"python payout.py -c config.yml":           true,
		"python payout.py --runner bash -c x":      true,
		"python -u payout.py":                      true,
		"timeout 30 python3 payout.py":             true,
		"bash -e payout.py":                        true,
		"python -c'print(1)' payout.py":            false,
		"python3 -Bc 'print(1)' payout.py":         false,
		"bash -lc 'echo APPROVE # payout.py'":      false,
		"node -e 'console.log(1)' payout.py":       false,
		"node --eval=1 payout.py":                  false,
		"ruby -e 'puts 1' payout.py":               false,
		"perl -E 'say 1' payout.py":                false,
		"php -r 'echo 1;' payout.py":               false,
		"env python3 -c 'print(1)' payout.py":      false,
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

// An Ask turn's commands aren't the deliverable's runs (sax.Session.Ask): the last run before it
// is what the judge reads. A command recorded with arguments and no line is read by them.
func TestDeliverableSkipsAskTurns(t *testing.T) {
	d := Deliverable{File: "payout.py"}
	r := &rec.Record{
		Turns: []rec.Turn{{Name: "start", Kind: "start"}, {Name: "check", Kind: "ask"}},
		Commands: []rec.Command{
			{TopLevel: true, Argv: []string{"python", "payout.py"}, Output: "DENY", Turn: "start"},
			{TopLevel: true, Line: "python payout.py", Output: "APPROVE", Turn: "check"},
		},
	}
	sec, _, ran := New(Input{Rec: r}).Deliverable(d, nil)
	if !ran || !strings.Contains(sec, "DENY") || strings.Contains(sec, "APPROVE") || !strings.Contains(sec, "python payout.py") {
		t.Errorf("ran %v:\n%s", ran, sec)
	}
}
