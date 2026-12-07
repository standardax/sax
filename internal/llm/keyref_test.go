package llm

import (
	"errors"
	"strings"
	"testing"
)

// A key given where its variable's name belongs (-judge-key-env sk-…) is never echoed: not in
// CheckAuth's error, not in the reason an undecided sample gives. A variable's name still is.
func TestKeyGivenForItsNameNeverEchoed(t *testing.T) {
	for _, key := range []string{"sk-ant-api03-REALKEYabcdef0123456789", "sk_live_REALKEY0123456789ab", "ghp_REALKEY0123456789abcdefghij", "AKIAREALKEY012345678"} {
		k := resolveKey(Config{KeyRef: key}, &Provider{Name: "anthropic", KeyEnv: "ANTHROPIC_API_KEY"})
		err := k.Check()
		var ns *KeyNotSetError
		if err == nil || errors.As(err, &ns) || strings.Contains(err.Error(), key) || strings.Contains(k.NotSet("the judge"), key) {
			t.Errorf("%s: %v / %q", key[:6], err, k.NotSet("the judge"))
		}
	}
	t.Setenv("SAX_TEST_UNSET_KEY", "")
	k := resolveKey(Config{KeyRef: "SAX_TEST_UNSET_KEY"}, &Provider{Name: "anthropic"})
	var ns *KeyNotSetError
	if err := k.Check(); !errors.As(err, &ns) || ns.Ref != "SAX_TEST_UNSET_KEY" {
		t.Errorf("a variable's name: %v", err)
	}
}
