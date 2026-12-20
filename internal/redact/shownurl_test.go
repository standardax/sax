package redact

import (
	"strings"
	"testing"
)

// TestShownURL: a URL in a message never shows its user, password, query or fragment, whether or
// not it parses; a secret reference is shown as it is; a key pasted where a URL belongs is hidden.
func TestShownURL(t *testing.T) {
	gh := "gh" + "p_" + "Ex4mple0example1EXAMPLE2example3EXAM"
	for in, want := range map[string]string{
		"https://api.acme.example/v1/x":                 "https://api.acme.example/v1/x",
		"https://admin:hunter2@api.acme.example/v1":     "https://…@api.acme.example/v1",
		"https://admin:hunter2@api.acme.example:bad/v1": "https://…@api.acme.example:bad/v1",
		"https://admin:hun#ter2@api.acme.example/v1":    "https://…@api.acme.example/v1",
		"https://admin:hun?ter2@api.acme.example/v1":    "https://…@api.acme.example/v1",
		"https://api.acme.example/v1?token=hunter2":     "https://api.acme.example/v1?…",
		"https://api.acme.example/v1#hunter2?x=1":       "https://api.acme.example/v1?…",
		"https://api.acme.example/v1#hunter2":           "https://api.acme.example/v1#…",
		"api.acme.example/v1?token=hunter2":             "api.acme.example/v1?…",
		"op://Vault/Item/field":                         "op://Vault/Item/field",
		"gcpsm://proj/name/3":                           "gcpsm://proj/name/3",
		"file:///home/me/key":                           "file:///home/me/key",
		gh:                                              "…",
	} {
		if got := ShownURL(in); got != want {
			t.Errorf("ShownURL(%q) = %q, want %q", in, got, want)
		}
		if got := ShownURL(in); strings.Contains(got, "hunter2") || strings.Contains(got, "Ex4mple0") {
			t.Errorf("ShownURL(%q) = %q: a secret shows", in, got)
		}
	}
}

// TestShownURLOddShapes: the shapes that don't read as a URL with a scheme and authority still
// hide a password, a query and a key.
func TestShownURLOddShapes(t *testing.T) {
	for _, in := range []string{
		"host/x?token=hunter2&next=https://a/b",
		"admin:hunter2@api.acme.example/v1",
		"//admin:hunter2@host/x",
		"https://admin:hun/ter2@host/v1",
		"https:/admin:hunter2@host/x",
		"mailto:admin:hunter2@host",
		"https://[::1]:bad/x?k=hunter2",
		"https://admin:hun/te?r2@host/v1",
	} {
		if got := ShownURL(in); strings.Contains(got, "hunter2") || strings.Contains(got, "ter2") {
			t.Errorf("ShownURL(%q) = %q", in, got)
		}
	}
	if got := ShownURL("https://registry.example/@scope/pkg"); got != "https://registry.example/@scope/pkg" {
		t.Errorf("an @ in a path: %q", got)
	}
	key := "sk_test_" + "PASTEDKEYVALUE1234567890"
	for _, in := range []string{"pasted-" + key, "x=" + key, "a," + key} {
		if got := ShownText(in); strings.Contains(got, "PASTEDKEYVALUE") {
			t.Errorf("ShownText(%q) = %q", in, got)
		}
	}
}
