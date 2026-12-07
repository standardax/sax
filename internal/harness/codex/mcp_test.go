package codex

import "testing"

// A server name that isn't a bare TOML key is quoted in Codex's table header: it stays one key,
// never a dotted path or the header's end. A bare one is written as it is.
func TestTOMLKey(t *testing.T) {
	for in, want := range map[string]string{"notes": "notes", "my-server_2": "my-server_2", "a.b": `"a.b"`, "x]\n[evil": `"x]\n[evil"`} {
		if got := tomlKey(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}
