package configv2

import (
	"os"
	"path/filepath"
	"runtime/metrics"
	"testing"
	"time"
)

// allocated is the bytes the process has allocated so far (runtime/metrics: no stop-the-world).
func allocated() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// maxFuzzAlloc is the most one fuzz input may allocate: a 64 KiB source that needs more is a
// quadratic or exponential expansion, whatever its time.
const maxFuzzAlloc = 512 << 20

// Any source, YAML or JSON, loads or is refused with diagnostics, in bounded time and memory, and
// never crashes. Each input is written to one folder made once, alone in it, so an include or a
// folder it names reads nothing outside it, nor an earlier input. A key whose class is
// live always expands live (-allow-live reads it).
func FuzzLoad(f *testing.F) {
	for _, s := range []string{
		base + "cases:\n  - {id: c, task: t, verify: [{reads: 'GET /e', body: {a: b}}]}\n",
		`{"version": 2, "product": "x", "domains": ["x.example"], "pick": {"prompts": [{"id": "a", "text": "b"}], "peers": ["y"]}}`,
		"version: 2\nproduct: x\ninclude: [a.yaml]\n",
		"version: 2\na: &x [1]\nb: *x\n",
		"{}",
		base + "keys:\n  - {name: issued, role: agent, class: live, scope: ['api.acme-mail.example/*']}\ncases:\n" + good,
		base + "step_sets:\n  a: [{use: b}, {get: /x, save: [{state: s, from: id}]}]\n  b: [{use: a}]\ncases:\n" + good,
	} {
		f.Add(s[0] == '{', []byte(s))
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, json bool, b []byte) {
		if len(b) > 64<<10 {
			return
		}
		name, other := "sax.yaml", "sax.json"
		if json {
			name, other = other, name
		}
		// The folder holds this input alone: the other name, an earlier input's, is taken away.
		if err := os.Remove(filepath.Join(dir, other)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		start, a0 := time.Now(), allocated()
		exp, ds := Load(p)
		if d := time.Since(start); d > 20*time.Second {
			t.Fatalf("took %v", d)
		}
		if a := allocated() - a0; a > maxFuzzAlloc {
			t.Fatalf("allocated %d MiB", a>>20)
		}
		if exp == nil || ds.HasErrors() {
			return
		}
		src, _ := Read(p)
		if src == nil {
			return
		}
		creds := credentialsOf(t, exp.Document)
		for _, k := range itemsOf(src.Root.Get("keys")) {
			if text(k.Get("class")) == "live" {
				if live, _ := creds[text(k.Get("name"))]["live"].(bool); !live {
					t.Fatalf("the key %s is class: live and expands without live", text(k.Get("name")))
				}
			}
		}
		if a := src.Root.Get("api"); a != nil && text(a.Get("class")) == "live" && a.Get("key") != nil {
			if live, _ := creds["key"]["live"].(bool); !live {
				t.Fatal("api is class: live and its key expands without live")
			}
		}
	})
}
