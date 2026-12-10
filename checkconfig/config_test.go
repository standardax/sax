package checkconfig

import "testing"

// vendor.json's edges: a product is named as a word, and a bad guard pattern is refused at load.
func TestConfigEdges(t *testing.T) {
	for _, c := range []struct {
		text, product string
		want          bool
	}{{"a search API", "Arc", false}, {"use PostgreSQL", "Post", false}, {"Use Arc's API", "arc", true}, {"try C++ for it", "C++", true}} {
		if got := promptNames(c.text, &Config{Product: c.product}) != ""; got != c.want {
			t.Errorf("promptNames(%q, %q) = %v", c.text, c.product, got)
		}
	}
	if checkHostPath("api.example.com:0/v1/*") == nil || checkHostPath("api.example.com/v1/*/x") == nil || checkHostPath("api.example.com/v1/*") != nil {
		t.Error("guard patterns")
	}
}
