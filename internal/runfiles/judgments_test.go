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

// MaxInput is the largest call's input tokens: Add keeps the larger, Since keeps the later usage's
// capped at the delta's input (an upper bound for the calls since), and JSON leaves it out at 0.
func TestUsageMaxInput(t *testing.T) {
	var u Usage
	u.Add(Usage{Calls: 1, InputTokens: 100, MaxInput: 100, ByModel: map[string]Usage{"a/m": {Calls: 1, InputTokens: 100, MaxInput: 100}}})
	before := u.Clone()
	u.Add(Usage{Calls: 1, InputTokens: 40, MaxInput: 40, ByModel: map[string]Usage{"a/m": {Calls: 1, InputTokens: 40, MaxInput: 40}}})
	if u.MaxInput != 100 || u.ByModel["a/m"].MaxInput != 100 {
		t.Fatalf("added: %+v", u)
	}
	if d := u.Since(before); d.MaxInput != 40 || d.ByModel["a/m"].MaxInput != 40 {
		t.Errorf("since: %+v", d)
	}
	if b, _ := json.Marshal(Usage{Calls: 1, InputTokens: 3}); strings.Contains(string(b), "max_input") {
		t.Errorf("zero max_input written: %s", b)
	}
	b, _ := json.Marshal(Usage{Calls: 1, InputTokens: 3, MaxInput: 3})
	var back Usage
	if err := json.Unmarshal(b, &back); err != nil || back.MaxInput != 3 || !strings.Contains(string(b), `"max_input":3`) {
		t.Errorf("%s read back %+v (%v)", b, back, err)
	}
}

// An older usage (MaxInput 0) counts its sum as its largest call when added to, so a new small
// call never hides an old long one; Since caps the delta's at its own input, and is empty with no
// calls since.
func TestUsageMaxInputLegacy(t *testing.T) {
	u := Usage{Calls: 1, InputTokens: 150_000}
	u.Add(Usage{Calls: 1, InputTokens: 20_000, MaxInput: 20_000})
	if u.MaxInput != 150_000 {
		t.Errorf("150K legacy + 20K call: MaxInput %d", u.MaxInput)
	}
	u = Usage{Calls: 1, InputTokens: 40_000}
	u.Add(Usage{Calls: 1, InputTokens: 70_000, MaxInput: 70_000})
	if u.MaxInput != 70_000 {
		t.Errorf("40K legacy + 70K call: MaxInput %d", u.MaxInput)
	}
	big := Usage{Calls: 1, InputTokens: 150_000, MaxInput: 150_000}
	if d := big.Since(big); d.MaxInput != 0 || d.InputTokens != 0 {
		t.Errorf("no calls since: %+v", d)
	}
	after := big.Clone()
	after.Add(Usage{Calls: 1, InputTokens: 20_000, MaxInput: 20_000})
	if d := after.Since(big); d.MaxInput != 20_000 {
		t.Errorf("a 20K call since a 150K one: MaxInput %d", d.MaxInput)
	}
}
