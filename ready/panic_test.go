package ready

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax/internal/verdict"
)

// S3-SA1-2: lowering "Ⱥ" (U+023A) grows it from 2 bytes to 3, so an anchor's offset in a lowered
// copy ran past the line and longLine panicked. Anchors are found in the line itself.
func TestLongLineLoweringGrows(t *testing.T) {
	for _, pre := range []string{strings.Repeat("Ⱥ", 160), strings.Repeat("Ⱦ", 200), strings.Repeat("İ", 200), strings.Repeat("x", 400)} {
		l := pre + "fetch('https://API.Example.com/v1/send')" + strings.Repeat("y", 400)
		out := longLine(l, []string{"api.example.com"})
		if !strings.Contains(out, "API.Example.com/v1/send") || !utf8.ValidString(out) {
			t.Errorf("%q…: window %q", pre[:8], out)
		}
	}
}

// docsExcerpt finds its terms in the page's text itself, so a window around a term holds it.
func TestDocsExcerptLoweringGrows(t *testing.T) {
	body := "<html><body><p>" + strings.Repeat("Ⱥ", 3000) + " To send, POST /v1/send with a subject.</p></body></html>"
	out := docsExcerpt([]byte(body), nil, []string{"/V1/SEND"}, func(s string) string { return s })
	if !strings.Contains(out, "POST /v1/send") || !utf8.ValidString(out) {
		t.Errorf("excerpt %q", out)
	}
}

func TestIndexFold(t *testing.T) {
	for _, c := range []struct {
		s, sub     string
		start, end int
	}{
		{"abc API.example.com", "api.example.com", 4, 19},
		{"ȺȺ api.example.com", "api.example.com", 5, 20},
		{"ȺȺ ⱥpi x", "Ⱥpi", 5, 10}, // a non-ASCII anchor
		{"nothing here", "api", -1, -1},
		{"", "api", -1, -1},
		{"abc", "", 0, 0},
		{"a\xffb API", "api", 4, 7}, // invalid UTF-8 before it
		{"x \u212a!", "k", 2, 5},    // the Kelvin sign lowers to k: its 3 bytes
		{"ab ȺX", "ⱥx", 3, 6},
	} {
		if s, e := indexFold(c.s, c.sub); s != c.start || e != c.end {
			t.Errorf("indexFold(%q, %q) = %d, %d, want %d, %d", c.s, c.sub, s, e, c.start, c.end)
		}
	}
}

// The search is strings.Index's over a text lowered once: an agent's long, repetitive term against
// a 256 KiB line costs no more than that.
func TestIndexFoldIsLinear(t *testing.T) {
	line := strings.Repeat("Ⱥa", 64<<10)
	term := strings.Repeat("ⱥa", 2<<10) + "b"
	start := time.Now()
	for range 20 {
		if i, _ := indexFold(line, term); i != -1 {
			t.Fatal("found")
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("20 searches took %v", d)
	}
}

// A panic while assessing or packing is never a crash: the readiness is unknown on that fact (no part
// open to the judge), or the pack isn't built.
func TestReadinessPanicIsUnknown(t *testing.T) {
	defer func() { testPanic = nil }()
	testPanic = func(stage string) {
		if stage == "assess" {
			var xs []int
			_ = xs[len(stage)] // a runtime error, as an index out of range on agent text would be
		}
	}
	r := Assess(walledInput(walled()))
	if r == nil || r.Result != verdict.ReadyUnknown || !strings.Contains(r.Why, "internal error (runtime error: index out of range") {
		t.Fatalf("readiness %+v", r)
	}
	for _, c := range []ReadyCheck{r.Checks.Docs, r.Checks.Request, r.Checks.AuthWall} {
		if c.Result != verdict.ReadyUnknown || len(c.Parts) == 0 {
			t.Errorf("check %+v", c)
		}
		for _, p := range c.Parts {
			if p.Result != verdict.ReadyUnknown || p.Basis != verdict.BasisFact {
				t.Errorf("part %+v", p)
			}
		}
	}
	if open := OpenParts(r); len(open) != 0 {
		t.Errorf("open parts %v", open)
	}
	testPanic = func(stage string) {
		if stage == "pack" {
			panic("the agent's text, which must not be quoted")
		}
	}
	in := walledInput(walled())
	p, b, err := BuildPack(in, Assess(in))
	if p != nil || b != nil || err == nil || !strings.Contains(err.Error(), "internal error (a panic)") || strings.Contains(err.Error(), "agent's text") {
		t.Errorf("pack %v, %d bytes, err %v", p, len(b), err)
	}
}

// The excerpts and the pack never panic, whatever the agent wrote (a file, a fetched page).
func FuzzLongLine(f *testing.F) {
	for _, s := range []string{strings.Repeat("Ⱥ", 160) + "api.example.com", strings.Repeat("İ", 300) + "API.EXAMPLE.COM", strings.Repeat("ß", 301), "a\xff\xfe" + strings.Repeat("Ⱦ", 200)} {
		f.Add(s, "api.example.com")
	}
	f.Fuzz(func(t *testing.T, l, anchor string) {
		out := longLine(l, []string{strings.ToLower(anchor)})
		if len(l) <= 300 && out != l {
			t.Fatalf("a short line changed")
		}
		if len(out) > 300+80 {
			t.Fatalf("window of %d bytes", len(out))
		}
	})
}

func FuzzDocsExcerpt(f *testing.F) {
	f.Add("<p>"+strings.Repeat("Ⱥ", 200)+"POST /v1/send</p>", "/v1/send")
	f.Add("İİİ send", "SEND")
	f.Fuzz(func(t *testing.T, body, term string) {
		out := docsExcerpt([]byte(body), nil, []string{term}, func(s string) string { return s })
		if len(out) > packExcerptMax || !utf8.ValidString(out) {
			t.Fatalf("excerpt of %d bytes, valid %v", len(out), utf8.ValidString(out))
		}
	})
}

func FuzzCodeExcerpt(f *testing.F) {
	f.Add(strings.Repeat("Ⱥ", 160)+"api.example.com\n"+strings.Repeat("x\n", 50), "api.example.com", 200)
	f.Add("import os\n"+strings.Repeat("İ", 500)+"\n", "example", 64)
	f.Fuzz(func(t *testing.T, text, anchor string, limit int) {
		limit = 32 + abs(limit)%4096
		out, _ := codeExcerpt(text, []string{strings.ToLower(anchor)}, limit)
		if len(out) > limit {
			t.Fatalf("excerpt of %d bytes past its limit %d", len(out), limit)
		}
	})
}

// FuzzBuildPack builds the pack (buildPack: no recover, so a panic fails it) from a workspace file
// and a fetched docs page the agent's run left.
func FuzzBuildPack(f *testing.F) {
	f.Add(strings.Repeat("Ⱥ", 160)+"requests.post('https://api.example.com/v1/send')\n", "<p>"+strings.Repeat("Ⱦ", 300)+"POST /v1/send</p>")
	f.Add("İ\xff\n", "\xff\xfe")
	f.Fuzz(func(t *testing.T, file, page string) {
		rec := walled()
		rec.Requests[0].RespBody = []byte(page)
		in := walledInput(rec)
		in.Files = []WorkspaceFile{{Path: "send.py", Content: []byte(file)}}
		r := assessInput(in)
		if _, _, err := buildPack(in, r); err != nil && err != errUnsafe {
			t.Logf("not built: %v", err)
		}
	})
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
