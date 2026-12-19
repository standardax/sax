package outrec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Records append in order and read back whole; nothing is written without the variable.
func TestWriteRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "records.jsonl")
	env := map[string]string{EnvVar: path}
	recs := []Record{
		{Kind: KindEstimate, Estimate: &Estimate{Stage: "use", Planned: "3 runs", USD: USD(1.04), Cases: []Case{{Case: "use/a", Plan: "claude-code · 1 run"}}}},
		{Kind: KindKey, Key: &Key{Ref: "VELLUMTIDE_LIVE_KEY", Class: "live", LiveNotice: true}},
		{Kind: KindReference, Item: &Item{Case: "use/a", State: "verified"}},
		{Kind: KindFinding, Item: &Item{State: "warning", Message: "no recorded sample"}},
	}
	for _, r := range recs {
		if err := Write(func(k string) string { return env[k] }, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Read(path)
	if err != nil || len(got) != len(recs) || got[0].Estimate.Stage != "use" || *got[0].Estimate.USD != 1.04 || got[1].Key.Ref != "VELLUMTIDE_LIVE_KEY" ||
		got[3].Item.Message != "no recorded sample" {
		t.Fatalf("%v %+v", err, got)
	}
	if err := Write(func(string) string { return "" }, recs[0]); err != nil {
		t.Errorf("unset: %v", err)
	}
	if got, err := Read(filepath.Join(t.TempDir(), "none")); err != nil || got != nil {
		t.Errorf("no file: %v %v", got, err)
	}
}

// A record without its kind's part, or with another's, is never written or read.
func TestCheck(t *testing.T) {
	for _, r := range []Record{{Kind: "other", Item: &Item{}}, {Kind: KindEstimate}, {Kind: KindKey, Key: &Key{}, Item: &Item{}}} {
		if err := r.Check(); err == nil {
			t.Errorf("%+v passed", r)
		}
	}
	path := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(path, []byte(`{"kind":"estimate"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("bad record read: %v", err)
	}
}
