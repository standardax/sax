package saxcmd

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
)

// Made-up keys pasted where a variable's name belongs: an Anthropic-style key, base64 with '='
// in it, and an upper-case key that passes the variable-name check.
var pastedKeys = []string{"sk-ant-api03-madeUpKey0123456789abcdef", "bWFkZS11cC1rZXk=", "A1B2C3D4E5F6G7H8J9K0"}

// -harness-key-env given a key never prints it back: not in sax-check's parse errors, not in the
// precheck's gates (which go into the saved report).
func TestHarnessKeyEnvNeverEchoed(t *testing.T) {
	for _, key := range pastedKeys {
		for _, arg := range []string{"claude-code=" + key, key} {
			var stdout, stderr bytes.Buffer
			parseOptions([]string{"-config", examplePath, "-harness-key-env", arg}, &stdout, &stderr)
			if out := stdout.String() + stderr.String(); strings.Contains(out, key) || strings.Contains(out, strings.TrimSuffix(key, "=")) {
				t.Errorf("parse of %q printed the key:\n%s", arg, out)
			}
		}
		c, err := LoadConfig(examplePath)
		if err != nil {
			t.Fatal(err)
		}
		ok := func(context.Context, string, string) (string, error) { return "", nil }
		o := gateOptions{harnesses: []string{"claude-code"}, mode: modeKeyless, suiteDir: t.TempDir(), docker: ok,
			getenv: func(string) string { return "" }, keys: map[string]string{"claude-code": key}, classifierKey: key, pick: true}
		for _, g := range envPrecheck(context.Background(), c, o) {
			if s := fmt.Sprint(g); strings.Contains(s, key) {
				t.Errorf("a gate printed the key: %s", s)
			}
		}
	}
}
