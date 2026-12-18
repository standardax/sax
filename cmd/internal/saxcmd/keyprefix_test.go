package saxcmd

import (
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
