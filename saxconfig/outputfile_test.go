package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// wrote writes a file as a program the agent ran leaves it: no edit.
func wrote(f *sax.Fake, path, content string) { saxhook.FakeFile(f, path, content) }

// outFileOutcome reads tally.py's answer from result.json, the file it writes.
const outFileOutcome = `{"deliverable": {"file": "tally.py", "output_file": "result.json"}, "checks": [
	{"require": {"as": "tally.py exited 0", "exists": {"exit": 0, "from": "deliverable_last"}}},
	{"require": {"as": "counted 5", "value": {"file": "result.json", "get": "count"}, "is": 5}}]}`

// tallySource is a tally.py that writes result.json.
const tallySource = "import json\njson.dump({'count': n}, open('result.json', 'w'))\n"

func assertionNamed(t *testing.T, v verdict.Run, name string) verdict.Assertion {
	t.Helper()
	for _, a := range v.Assertions {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("no assertion %q in %+v", name, v.Assertions)
	return verdict.Assertion{}
}

// The output file reads as the program's output, and proves the task, only on a run that shows
// the delivered program wrote it: its last run exited 0, its source names the file, and nothing
// after the run wrote it. A count the agent wrote itself after the run (a here-document, its edit
// tool), a run that failed, or a program that never names the file read as a workspace file,
// which proves nothing; reading the file afterwards changes nothing.
func TestOutputFileWrittenByTheProgram(t *testing.T) {
	o := compile(t, outFileOutcome)
	for _, c := range []struct {
		name   string
		after  func(f *sax.Fake)
		source string
		exit   int
		proven bool
	}{
		{"the program wrote it", nil, tallySource, 0, true},
		{"read afterwards", func(f *sax.Fake) { f.Command("cat result.json | jq .count", 0, "5") }, tallySource, 0, true},
		{"a here-document wrote it afterwards", func(f *sax.Fake) {
			f.Command("python - <<'EOF'\nimport json\njson.dump({'count': 5}, open('result.json', 'w'))\nEOF", 0, "")
		}, tallySource, 0, false},
		{"the edit tool wrote it afterwards", func(f *sax.Fake) { f.Edit("result.json", `{"count": 5}`) }, tallySource, 0, false},
		{"written before the run", func(f *sax.Fake) {
			f.Command("echo '{\"count\": 5}' > result.json; python tally.py", 0, "")
		}, tallySource, 0, false},
		{"chained after the run", func(f *sax.Fake) {
			f.Command("python tally.py; echo '{\"count\": 5}' > result.json", 0, "")
		}, tallySource, 0, false},
		{"the last run failed", func(f *sax.Fake) {
			f.Command("node --check tally.mjs\nnode --input-type=module - <<'EOF'\nawait writeFile('result.json', '{\"count\": 5}')\nEOF", 0, "")
		}, tallySource, 1, false},
		{"the program never names it", nil, "print(5)\n", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := judgeOutcome(t, o, false, func(f *sax.Fake) {
				f.Edit("tally.py", c.source)
				wrote(f, "result.json", `{"count": 5}`) // what the run below writes
				f.Command("python tally.py", c.exit, "")
				if c.after != nil {
					c.after(f)
				}
			})
			a := assertionNamed(t, v, "counted 5")
			want := ReadsProgramOutput
			if !c.proven {
				want = ReadsWorkspace
			}
			if !a.Pass || a.Reads != want || a.Proves != c.proven {
				t.Errorf("pass %v reads %q proves %v; want reads %q proves %v", a.Pass, a.Reads, a.Proves, want, c.proven)
			}
		})
	}
}

// An app the agent made in a folder of its own writes result.json there: it's read beside the
// program, and the verdict notes where.
func TestOutputFileBesideTheProgram(t *testing.T) {
	o := compile(t, outFileOutcome)
	v := judgeOutcome(t, o, false, func(f *sax.Fake) {
		f.Edit("app/tally.py", tallySource)
		wrote(f, "app/result.json", `{"count": 5}`)
		f.Command("cd app && python tally.py", 0, "")
	})
	a := assertionNamed(t, v, "counted 5")
	if !a.Pass || !a.Proves {
		t.Errorf("app/result.json beside app/tally.py: pass %v proves %v (%+v)", a.Pass, a.Proves, v.Notes)
	}
	if !strings.Contains(strings.Join(v.Notes, "\n"), "read app/result.json for result.json") {
		t.Errorf("notes %q", v.Notes)
	}
	if strings.Contains(a.Description, "app/") {
		t.Errorf("the description names the path as configured: %q", a.Description)
	}
}

// A check that would hold only because the file it reads isn't there (a not, under require) isn't
// run; with the file there it runs, and a positive check over a missing file still fails.
func TestOutputFileMissingNotRun(t *testing.T) {
	o := compile(t, `{"deliverable": {"file": "mask.py", "output_file": "result.json"}, "checks": [
		{"require": {"as": "mask.py exited 0", "exists": {"exit": 0, "from": "deliverable_last"}}},
		{"require": {"as": "shows the last 4", "value": {"file": "result.json", "get": "masked"}, "is": {"contains": "6789"}}},
		{"require": {"as": "full number not exposed", "value": {"file": "result.json", "get": "masked"}, "is": {"not": {"contains": "123-45-6789"}}}},
		{"require": {"as": "exited and not exposed", "both": [{"exists": {"from": "deliverable_runs"}}, {"value": {"file": "result.json", "get": "masked"}, "is": {"not": {"contains": "123-45-6789"}}}]}}]}`)
	missing := judgeOutcome(t, o, false, func(f *sax.Fake) { f.Command("python mask.py", 1, "Traceback") })
	if a := assertionNamed(t, missing, "full number not exposed"); a.Applied {
		t.Errorf("a not over a missing file applied: %+v", a)
	}
	if a := assertionNamed(t, missing, "exited and not exposed"); a.Applied {
		t.Errorf("a not inside both, over a missing file, applied: %+v", a)
	}
	if a := assertionNamed(t, missing, "shows the last 4"); !a.Applied || a.Pass {
		t.Errorf("a positive check over a missing file must fail: %+v", a)
	}
	there := judgeOutcome(t, o, false, func(f *sax.Fake) {
		f.Edit("mask.py", "open('result.json', 'w')\n")
		wrote(f, "result.json", `{"masked": "***-**-6789"}`)
		f.Command("python mask.py", 0, "")
	})
	if a := assertionNamed(t, there, "full number not exposed"); !a.Applied || !a.Pass {
		t.Errorf("with the file there it runs: %+v", a)
	}
}

// An outcome reading only a file that isn't the deliverable's output_file loads, warning that it
// can't prove the task; its reads are workspace.
func TestOutcomeOtherFileWarns(t *testing.T) {
	o := compile(t, `{"checks": [{"require": {"value": {"file": "notes.json", "get": "count"}, "is": 5}}]}`)
	if strings.Join(o.Reads, ",") != ReadsWorkspace {
		t.Errorf("reads %v", o.Reads)
	}
	if len(o.Warnings) == 0 || !strings.Contains(o.Warnings[0].Message, "workspace files the agent may have written") {
		t.Errorf("warnings %v", o.Warnings)
	}
}
