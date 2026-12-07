package llm

import "testing"

// A Clone's ByModel is its own: adding to the original leaves it as it was.
func TestUsageClone(t *testing.T) {
	u := Usage{Calls: 1, ByModel: map[string]Usage{"a/m": {Calls: 1, InputTokens: 10}}}
	c := u.Clone()
	u.Add(Usage{Calls: 1, ByModel: map[string]Usage{"a/m": {Calls: 1, InputTokens: 10}}})
	if c.ByModel["a/m"].Calls != 1 || u.ByModel["a/m"].Calls != 2 || c.Calls != 1 {
		t.Errorf("clone %+v, original %+v", c, u)
	}
	if d := u.Since(c); d.Calls != 1 || d.ByModel["a/m"].InputTokens != 10 {
		t.Errorf("since %+v", d)
	}
}
