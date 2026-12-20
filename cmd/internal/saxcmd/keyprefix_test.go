package saxcmd

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/standin"
)

// A long structured key_prefix, such as a deployment-scoped key's "dev:<deployment>|", is
// accepted, and the keyless stand-in leaves room past it, so a keyless run's placeholder keeps it
// too. A key_prefix over 64 characters or with a control character is refused, and so is an
// example too short past key_prefix to shape a placeholder (it would drop the prefix).
func TestLongStructuredKeyPrefix(t *testing.T) {
	const pfx = "dev:quiet-falcon-650|"
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	c.Credential.Example, c.Credential.KeyPrefix = "", pfx
	if err := c.Validate(); err != nil {
		t.Fatalf("a 21-character key_prefix: %v", err)
	}
	like := c.credential(modeKeyless).PlaceholderLike["key"]
	if !standin.DeclaredPrefixFits(pfx, like) {
		t.Errorf("keyless stand-in %q leaves no room past %q", like, pfx)
	}
	for _, bad := range []struct{ prefix, example, want string }{
		{strings.Repeat("ab_", 22), "", "credential.key_prefix: 66 characters, over 64"},
		{"dev:a\nb|", "", "credential.key_prefix: holds a control character"},
		{pfx, pfx + "Zk9xR2Q0abcdef", "credential.example: too short past key_prefix"},
	} {
		c.Credential.KeyPrefix, c.Credential.Example = bad.prefix, bad.example
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("key_prefix %q, example %q: %v, want %q", bad.prefix, bad.example, err, bad.want)
		}
	}
}

// A key whose structured start ("dev:<deployment>|") its stand-in would randomize is warned
// about, from credential.example in validate's warnings and from the real key in the keyed
// precheck, naming the variable; key_prefix covering the start silences both. Neither warning
// shows the example, the key or the prefix.
func TestStandInShapeWarning(t *testing.T) {
	const pfx = "dev:quiet-falcon-650|"
	real := pfx + strings.Repeat("eyJ2MiI6Ij", 5) + "Zk9x+/="
	example := pfx + strings.Repeat("0123456789abcdef", 3)
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	c.Credential.Secret = "DEPLOY_REAL"
	gates := func() []string {
		ok := func(context.Context, string, string) (string, error) { return "", nil }
		o := gateOptions{harnesses: []string{"claude-code"}, mode: modeKeyed, suiteDir: t.TempDir(), docker: ok,
			getenv: func(k string) string {
				if k == "DEPLOY_REAL" {
					return real
				}
				return "set"
			}}
		var out []string
		for _, g := range envPrecheck(context.Background(), c, o) {
			s := fmt.Sprint(g)
			if strings.Contains(s, "structured text") {
				out = append(out, s)
			}
		}
		return out
	}
	noLeak := func(s string) {
		t.Helper()
		for _, v := range []string{real, example, pfx, "quiet-falcon", "eyJ2"} {
			if strings.Contains(s, v) {
				t.Errorf("a warning shows a value: %s", s)
			}
		}
	}
	c.Credential.Example, c.Credential.KeyPrefix = example, ""
	if w := c.StandInShapeWarnings(); len(w) != 1 || !strings.Contains(w[0], "credential.example starts with structured text") {
		t.Errorf("example without key_prefix: %q", w)
	} else {
		noLeak(w[0])
	}
	if g := gates(); len(g) != 1 || !strings.Contains(g[0], "DEPLOY_REAL starts with structured text") {
		t.Errorf("real key without key_prefix: %q", g)
	} else {
		noLeak(g[0])
	}
	c.Credential.KeyPrefix = pfx
	if w, g := c.StandInShapeWarnings(), gates(); len(w)+len(g) != 0 {
		t.Errorf("key_prefix covers the start: %q %q", w, g)
	}
	// Another deployment's key isn't covered by this key_prefix.
	real = "dev:other-whale-123|" + strings.Repeat("eyJ2MiI6Ij", 5) + "Zk9x+/="
	if g := gates(); len(g) != 1 {
		t.Errorf("a key key_prefix doesn't fit: %q", g)
	}
	// No structured start: nothing to say.
	c.Credential.Example, c.Credential.KeyPrefix = "sk_test_"+strings.Repeat("0123456789abcdef", 2), ""
	real = "sk_test_51Hrealrealrealrealrealreal01"
	if w, g := c.StandInShapeWarnings(), gates(); len(w)+len(g) != 0 {
		t.Errorf("no structured start: %q %q", w, g)
	}
}
