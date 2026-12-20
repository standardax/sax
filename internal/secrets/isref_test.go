package secrets

import (
	"errors"
	"testing"

	"github.com/standardax/sax/internal/optin"
)

// IsRef is the one rule for a reference: an upper-case name nothing reads as a key, or a URI of a
// scheme sax knows, its syntax checked whether or not its package is linked.
func TestIsRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"ACME_INTEGRATIONTESTING_KEY": true, "ACME_V2INTEGRATION1": true, "_ACME_KEY": true, "ACME__KEY": true, "A": true,
		"acme_key": false, "Acme_Key": false, "1ACME": false, "ACME-KEY": false, "": false,
		"sk_live_abcdefghijklmnop1234": false, "AKIAABCDEFGHIJKLMNOP": false,
		"file:///etc/acme/key": true, "file://relative": false,
		"op://Vault/Item/field": true, "op://Vault/Item/section/field": true, "op://bad": false, "op://v/-flag/f": false,
		"gcpsm://my-project/name": true, "gcpsm://my-project/name/latest": true, "gcpsm://x": false,
		"awssm://a/b": true, "unknown://a": false,
	} {
		if got := IsRef(ref); got != want {
			t.Errorf("IsRef(%q) = %v, want %v", ref, got, want)
		}
	}
	// An unlinked scheme's bad syntax says what the syntax is, never that its package is missing.
	if err := Check("op://bad"); err == nil || errors.As(err, new(*optin.Error)) {
		t.Errorf("op://bad: %v", err)
	}
}
