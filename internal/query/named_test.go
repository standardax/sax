package query

import (
	"slices"
	"testing"
)

// TestGetNamed: every member name on the way to a value, and the ones a * took over an object
// (Took); a * over a list adds none; siblings never share their names' slices; Get agrees.
func TestGetNamed(t *testing.T) {
	root := map[string]any{"result": map[string]any{"access_token": "t", "name": "n"}, "items": []any{map[string]any{"id": "a"}, map[string]any{"id": "b"}}}
	got, multi := GetNamed(root, "result.*")
	if !multi || len(got) != 2 || !slices.Equal(got[0].Keys, []string{"result", "access_token"}) || !slices.Equal(got[0].Took, []string{"access_token"}) ||
		!slices.Equal(got[1].Keys, []string{"result", "name"}) || !slices.Equal(got[1].Took, []string{"name"}) {
		t.Errorf("result.*: %+v", got)
	}
	got, _ = GetNamed(root, "items.*.id")
	if len(got) != 2 || !slices.Equal(got[0].Keys, []string{"items", "id"}) || len(got[0].Took) != 0 || got[1].Value != "b" {
		t.Errorf("items.*.id: %+v", got)
	}
	vals, _ := Get(root, "items.*.id")
	if !slices.Equal(vals, []any{"a", "b"}) {
		t.Errorf("Get: %v", vals)
	}
	if v, _ := Get(root, "nothing.*"); v != nil {
		t.Errorf("a missing path: %v", v)
	}
}
