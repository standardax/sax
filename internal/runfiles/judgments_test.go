package runfiles

import (
	"encoding/json"
	"strings"
	"testing"
)

// A judgments.json in the usage names a sax before schema version 2 wrote is an error wherever
// it's decoded: ParseJudgments, and a plain json.Unmarshal of results.Judgments too, never zero
// spend. This version's names read.
func TestOldUsageNamesRefused(t *testing.T) {
	for _, b := range []string{
		`{"entries":{},"usage":{"calls":7,"input_tokens":120000,"output_tokens":9000}}`,
		`{"entries":{},"usage":{"calls":7,"input":120000,"output":9000,"by_model":{"m":{"calls":7,"cached_tokens":5}}}}`,
	} {
		if _, err := ParseJudgments([]byte(b)); err == nil || !strings.Contains(err.Error(), "before schema version 2") {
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
