package results

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The decoders read bytes as Load reads a file: the same refusals, and a newer version is
// ErrNewerSchema, so a reader can say "read it with a newer sax".
func TestDecoders(t *testing.T) {
	type dec func([]byte) error
	wrap := func(f func([]byte) (any, error)) dec { return func(b []byte) error { _, err := f(b); return err } }
	decoders := map[string]dec{
		RecordFile:         wrap(func(b []byte) (any, error) { return DecodeRecord(b) }),
		VerdictFile:        wrap(func(b []byte) (any, error) { return DecodeVerdict(b) }),
		ClassificationFile: wrap(func(b []byte) (any, error) { return DecodeClassification(b) }),
		SelectionFile:      wrap(func(b []byte) (any, error) { return DecodeSelection(b) }),
		PickFile:           wrap(func(b []byte) (any, error) { return DecodePick(b) }),
		FixFile:            wrap(func(b []byte) (any, error) { return DecodeFix(b) }),
		VendorSpendFile:    wrap(func(b []byte) (any, error) { return DecodeVendorSpend(b) }),
	}
	for name, d := range decoders {
		for _, tc := range []struct {
			doc   string
			ok    bool
			newer bool
		}{
			{fmt.Sprintf(`{"schema_version":%d}`, SchemaVersion), true, false},
			{fmt.Sprintf(`{"schema_version":%d}`, SchemaVersion+1), false, true},
			{`{"schema_version":3}`, false, false},
			{`{}`, false, false},
			{`null`, false, false},
			{`{"schema_version":null}`, false, false},
			{`not json`, false, false},
		} {
			err := d([]byte(tc.doc))
			if (err == nil) != tc.ok || errors.Is(err, ErrNewerSchema) != tc.newer {
				t.Errorf("%s %s: %v", name, tc.doc, err)
			}
		}
	}
	// The bytes of a real run decode as Load reads them.
	b, err := os.ReadFile(filepath.Join("testdata", "runs", "fix", "candidate", "0", RecordFile))
	if err != nil {
		t.Fatal(err)
	}
	r, err := DecodeRecord(b)
	if err != nil || r.AgentUSD != 0.027289 {
		t.Fatalf("DecodeRecord: %+v, %v", r, err)
	}
	// Load's errors still name the file.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, RecordFile), []byte(`{"schema_version":99}`), 0o644)
	if _, err := Load(dir); err == nil || !strings.HasPrefix(err.Error(), filepath.Join(dir, RecordFile)+": schema_version 99 is newer") || !errors.Is(err, ErrNewerSchema) {
		t.Errorf("Load of a newer record: %v", err)
	}
	if _, err := DecodeJudgments([]byte(`null`)); err == nil {
		t.Error("DecodeJudgments took null")
	}
}

// report.json had no schema_version until it was versioned: one without it still reads, a newer
// one is ErrNewerSchema, and a version that was never written is refused.
func TestDecodeReport(t *testing.T) {
	for _, tc := range []struct {
		doc   string
		ok    bool
		newer bool
	}{
		{`{"product":"Acme","stages":[]}`, true, false},
		{fmt.Sprintf(`{"schema_version":%d,"product":"Acme"}`, SchemaVersion), true, false},
		{fmt.Sprintf(`{"schema_version":%d,"product":"Acme"}`, SchemaVersion+1), false, true},
		{`{"schema_version":0}`, false, false},
		{`{"schema_version":-1}`, false, false},
		{`{"schema_version":null}`, false, false},
		{`{"schema_version":"4"}`, false, false},
		{`null`, false, false},
	} {
		rep, err := DecodeReport([]byte(tc.doc))
		if (err == nil) != tc.ok || errors.Is(err, ErrNewerSchema) != tc.newer {
			t.Errorf("%s: %v", tc.doc, err)
		}
		if err == nil && rep.Product != "Acme" {
			t.Errorf("%s: product %q", tc.doc, rep.Product)
		}
	}
	// A report is written with the version this sax reads.
	b, err := json.Marshal(Report{Product: "Acme"})
	if err != nil || !strings.Contains(string(b), fmt.Sprintf(`"schema_version":%d`, SchemaVersion)) {
		t.Errorf("a report is written as %s (%v)", b, err)
	}
}

// Skipped is the stores' rule for a run's folder, plus sax-check's build module.
func TestSkipped(t *testing.T) {
	for rel, want := range map[string]bool{
		".build":                         true,
		".build/go.mod":                  true,
		"proxy/proxy.json":               true,
		"work/main.go":                   true,
		"home/.config/x":                 true,
		"record.tmp":                     true,
		"snap/work/a.tmp":                false,
		"snap/work/.build/x":             false, // the agent's own files
		"snap/work/.git/objects/ab/cdef": true,
		"record.json":                    false,
		"proxy/out/requests.jsonl":       false,
		"keyless/.build/x":               false, // relative to a run's folder, or sax-check's
	} {
		if got := Skipped(rel); got != want {
			t.Errorf("Skipped(%q) = %v, want %v", rel, got, want)
		}
	}
}

// SpendOf counts an agent run once, as the spend cap does: its classification.json when it has
// one, else its record.json; each part known or not.
func TestSpendOf(t *testing.T) {
	runs, err := Walk(filepath.Join("testdata", "runs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		s, ok := SpendOf(r)
		if !ok {
			t.Fatalf("%s: no spend", r.Dir)
		}
		switch {
		case r.Classification != nil:
			c := r.Classification
			if s.USD != c.CostUSD || s.AgentUSD != c.AgentUSD || s.JudgeUSD != c.JudgeUSD || s.Harness != c.Harness {
				t.Errorf("%s: %+v", r.Dir, s)
			}
		default:
			if s.USD != r.Record.AgentUSD+r.Record.JudgeUSD || s.Harness != r.Record.Harness.Name {
				t.Errorf("%s: %+v", r.Dir, s)
			}
		}
		if !s.Known() {
			t.Errorf("%s: unknown", r.Dir)
		}
	}
	for _, tc := range []struct {
		r            Run
		agent, judge bool
	}{
		{Run{Record: &Record{AgentUnpriced: "m"}}, false, true},
		{Run{Record: &Record{JudgeUnpriced: "m"}}, true, false},
		{Run{Record: &Record{AgentUnpriced: "m"}, Classification: &Classification{}}, true, true}, // the classification counts
		{Run{Classification: &Classification{Unpriced: true}}, false, true},
		{Run{Classification: &Classification{JudgeUnpriced: "m"}}, true, false},
	} {
		s, _ := SpendOf(tc.r)
		if s.AgentKnown != tc.agent || s.JudgeKnown != tc.judge || s.Known() != (tc.agent && tc.judge) {
			t.Errorf("%+v: %+v", tc.r, s)
		}
	}
	if _, ok := SpendOf(Run{Dir: "x"}); ok {
		t.Error("a run with neither file has spend")
	}
}
