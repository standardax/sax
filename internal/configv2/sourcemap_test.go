package configv2

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The source map stops marking deeper once its pointers add up to MaxExpansionBytes: a long key
// over many values (here inside the pick study) would otherwise make one long pointer a value,
// 1.3 GB from 121 KB. Where then names the nearest place above.
func TestSourceMapBounded(t *testing.T) {
	var b strings.Builder
	key := strings.Repeat("k", 60<<10)
	b.WriteString(`{"version": 2, "product": "x", "domains": ["x.example"], "docs": ["https://docs.x.example/"], "pick": {"prompts": [{"id": "a", "text": "b"}], "peers": [{"name": "p", "` + key + `": [0`)
	for range 20000 {
		b.WriteString(", 0")
	}
	b.WriteString(`]}], "` + key + `": [0`)
	for range 20000 {
		b.WriteString(", 0")
	}
	b.WriteString("]}}")
	dir := write(t, map[string]string{"sax.json": b.String()})
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	Load(filepath.Join(dir, "sax.json"))
	runtime.ReadMemStats(&m1)
	if a := m1.TotalAlloc - m0.TotalAlloc; a > 256<<20 {
		t.Errorf("allocated %d MiB", a>>20)
	}
	e := &expander{smap: map[string]Pos{}}
	n := &Node{Kind: List, Pos: Pos{File: "a", Line: 1}}
	for range 100 {
		n.Items = append(n.Items, &Node{Kind: Number, Pos: Pos{File: "a", Line: 2}})
	}
	e.markTree("/"+strings.Repeat("p", MaxExpansionBytes/50), n)
	if e.smapBytes > MaxExpansionBytes {
		t.Errorf("marked %d bytes", e.smapBytes)
	}
	x := &Expansion{SourceMap: e.smap}
	if w := x.Where("/" + strings.Repeat("p", MaxExpansionBytes/50) + "/99"); w == "" {
		t.Error("an unmarked item names no place")
	}
}

// A query parameter's name keeps its case in the expansion's api.auth; a header's is lowered.
func TestAuthQueryNameKeepsCase(t *testing.T) {
	for auth, want := range map[string]string{"query:apiKey": "query:apiKey", "header:X-Api-Key": "header:x-api-key", "bearer": "bearer", "Query:apiKey": "query:apiKey"} {
		if got := authLowered(auth); got != want {
			t.Errorf("%s: %s", auth, got)
		}
	}
	exp, ds := load(t, strings.Replace(base, "  class: test\n", "  class: test\n  auth: query:apiKey\n", 1)+"cases:\n"+good)
	if exp == nil {
		t.Fatal(ds)
	}
	if !strings.Contains(string(exp.Document), `"query:apiKey"`) {
		t.Errorf("auth lowered: %s", exp.Document)
	}
}
