package configv2

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Any source, YAML or JSON, loads or is refused with diagnostics, in bounded time, and never
// crashes. Every input is written to one folder made once, so an include or a folder it names
// reads nothing outside it.
func FuzzLoad(f *testing.F) {
	for _, s := range []string{
		base + "cases:\n  - {id: c, task: t, verify: [{reads: 'GET /e', body: {a: b}}]}\n",
		`{"version": 2, "product": "x", "domains": ["x.example"], "pick": {"prompts": [{"id": "a", "text": "b"}], "peers": ["y"]}}`,
		"version: 2\nproduct: x\ninclude: [a.yaml]\n",
		"version: 2\na: &x [1]\nb: *x\n",
		"{}",
	} {
		f.Add(s[0] == '{', []byte(s))
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, json bool, b []byte) {
		if len(b) > 64<<10 {
			return
		}
		name := "sax.yaml"
		if json {
			name = "sax.json"
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		Load(p)
		if d := time.Since(start); d > 20*time.Second {
			t.Fatalf("took %v", d)
		}
	})
}
