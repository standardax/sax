package rec

import (
	"encoding/json"
	"strings"
	"testing"
)

// A turn's cost is written rounded to the micro-dollar, as a record's dollars are, and left out
// when unknown.
func TestTurnCostRounded(t *testing.T) {
	r := Record{Turns: []Turn{{Name: "start", CostUSD: 0.061791200000000004}, {Name: "followup"}}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"cost_usd":0.061791}`) || strings.Count(string(b), `"cost_usd"`) != 2 || r.Turns[0].CostUSD != 0.061791200000000004 {
		t.Errorf("%s", b)
	}
}
