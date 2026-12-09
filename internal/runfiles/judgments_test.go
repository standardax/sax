package runfiles

import (
	"encoding/json"
	"strings"
	"testing"
)

// A judgments.json in the usage names a build from before sax's first release wrote is an error wherever
// it's decoded: ParseJudgments, and a plain json.Unmarshal of results.Judgments too, never zero
// spend. This version's names read.
func TestOldUsageNamesRefused(t *testing.T) {
	for _, b := range []string{
		`{"entries":{},"usage":{"calls":7,"input_tokens":120000,"output_tokens":9000}}`,
		`{"entries":{},"usage":{"calls":7,"input":120000,"output":9000,"by_model":{"m":{"calls":7,"cached_tokens":5}}}}`,
	} {
		if _, err := ParseJudgments([]byte(b)); err == nil || !strings.Contains(err.Error(), "before sax's first release") {
			t.Errorf("ParseJudgments(%s): %v", b, err)
		}
		var jf JudgmentsFile
		if err := json.Unmarshal([]byte(b), &jf); err == nil {
			t.Errorf("json.Unmarshal(%s) read %+v", b, jf.Usage)
		}
	}
	jf, err := ParseJudgments([]byte(`{"entries":{},"usage":{"calls":7,"input":120000,"cached":5,"output":9000,"by_model":{"m":{"calls":7,"input":120000,"output":9000}}}}`))
	if err != nil || jf.Usage.InputTokens != 120000 || jf.Usage.CachedTokens != 5 || jf.Usage.ByModel["m"].OutputTokens != 9000 {
		t.Errorf("this version's usage: %+v %v", jf.Usage, err)
	}
}

// Cache writes add and subtract like the other kinds, top level and by model; a model whose cache
// writes alone changed is in Since's result; a zero count is left out of the JSON.
func TestUsageCacheWrites(t *testing.T) {
	var u Usage
	u.Add(Usage{Calls: 1, InputTokens: 100, CacheWriteTokens: 40, ByModel: map[string]Usage{"a/m": {Calls: 1, InputTokens: 100, CacheWriteTokens: 40}}})
	before := u.Clone()
	u.Add(Usage{CacheWriteTokens: 5, ByModel: map[string]Usage{"a/m": {CacheWriteTokens: 5}}})
	if u.CacheWriteTokens != 45 || u.ByModel["a/m"].CacheWriteTokens != 45 {
		t.Fatalf("added: %+v", u)
	}
	d := u.Since(before)
	if d.CacheWriteTokens != 5 || d.ByModel["a/m"].CacheWriteTokens != 5 {
		t.Errorf("since: %+v", d)
	}
	b, _ := json.Marshal(Usage{Calls: 1, InputTokens: 3})
	if strings.Contains(string(b), "cache_write") {
		t.Errorf("zero cache writes written: %s", b)
	}
	b, _ = json.Marshal(Usage{Calls: 1, InputTokens: 3, CacheWriteTokens: 2})
	if !strings.Contains(string(b), `"cache_write":2`) {
		t.Errorf("cache writes not written: %s", b)
	}
	var back Usage
	if err := json.Unmarshal(b, &back); err != nil || back.CacheWriteTokens != 2 {
		t.Errorf("read back %+v (%v)", back, err)
	}
}
