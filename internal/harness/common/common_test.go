package common

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/price"
)

// The drivers' shared corpus: every driver records paths, command lines and URLs through these.

func TestRelPath(t *testing.T) {
	for in, want := range map[string]string{
		"/work/a.js": "a.js", "/work/src/../b.js": "b.js", "/work": ".", "/work/": ".", "/work/.": ".",
		"//work//c.js": "c.js", "/work/../etc/passwd": "/etc/passwd", "/workspace/x": "/workspace/x",
		"/tmp/x": "/tmp/x", "/tmp/../tmp/y": "/tmp/y", "rel/c.js": "rel/c.js", "": "",
	} {
		if got := RelPath(in); got != want {
			t.Errorf("RelPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		`echo hi`:                       {"echo", "hi"},
		`  a   'b c'  "d \"e\"" f\ g `:  {"a", "b c", `d "e"`, "f g"},
		`curl -H 'X: 1' ''`:             {"curl", "-H", "X: 1", ""},
		`echo 'unbalanced`:              {"echo", "'unbalanced"},
		"python3 -c 'print(1)'\nls -la": {"python3", "-c", "print(1)", "ls", "-la"},
		`cd x && ls`:                    {"cd", "x", "&&", "ls"},
		`echo "C:\tmp" "a\$b" "\\"`:     {"echo", `C:\tmp`, "a$b", `\`}, // as sh reads them
		"a\r\nb":                        {"a", "b"},
		"":                              nil,
	} {
		if got := SplitArgs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("SplitArgs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestURLsIn(t *testing.T) {
	got := URLsIn(`see https://a.example/x. and (https://b.example/y) "https://a.example/x" [https://c.example/z]`)
	want := []string{"https://a.example/x", "https://b.example/y", "https://c.example/z"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("URLsIn = %q, want %q", got, want)
	}
}

func TestLookupPrice(t *testing.T) {
	prices := map[string]price.Price{"claude-sonnet-5-5": {Input: 3}, "openrouter/x": {Input: 9}}
	for model, want := range map[string]float64{"anthropic/claude-sonnet-5-5": 3, "claude-sonnet-5-5": 3, "openrouter/x": 9} {
		if p, ok := LookupPrice(prices, model); !ok || p.Input != want {
			t.Errorf("LookupPrice(%q) = %v %v", model, p, ok)
		}
	}
	for _, model := range []string{"", "nope", "anthropic/nope"} {
		if _, ok := LookupPrice(prices, model); ok {
			t.Errorf("LookupPrice(%q) found a price", model)
		}
	}
}

func TestTail(t *testing.T) {
	if got := Tail([]byte("  short \n"), 10); got != "short" {
		t.Errorf("Tail = %q", got)
	}
	if got := Tail([]byte("0123456789"), 4); got != "…6789" {
		t.Errorf("Tail = %q", got)
	}
	// Never a broken character: "é" is two bytes.
	if got := Tail([]byte("aéé"), 3); got != "…é" {
		t.Errorf("Tail = %q", got)
	}
}

// Each harness that registers the model providers gets its own copy.
func TestModelProvidersAreFresh(t *testing.T) {
	a := ModelProviders()
	a["anthropic"].Scope[0].Host = "evil"
	delete(a, "openai")
	if b := ModelProviders(); b["anthropic"].Scope[0].Host != "api.anthropic.com" || b["openai"].KeyVar == "" {
		t.Errorf("%v", b)
	}
}

// A session ID is passed back to a CLI only as one plain token, never one it would read as a flag.
func TestResumeID(t *testing.T) {
	for id, want := range map[string]bool{"5b1d6c0e-0000-4000-8000-000000000003": true, "ses_abc": true, "thread.1": true,
		"": false, "-x": false, "--resume=other": false, "a b": false, "a\nb": false, strings.Repeat("a", 129): false} {
		if got := ResumeID(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}
