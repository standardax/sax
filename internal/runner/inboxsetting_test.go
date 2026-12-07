package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/secrets"
)

// An inbox provider's setting (a Mailtrap account ID) is resolved but not redacted; its secret
// (the API token) is.
func TestInboxSettingIsNotRedacted(t *testing.T) {
	t.Setenv("SAX_TEST_MAILTRAP_ACCOUNT", "12345678")
	t.Setenv("SAX_TEST_MAILTRAP_TOKEN", "0123456789abcdef0123456789abcdef")
	r := &run{spec: Spec{Secrets: secrets.NewResolver(secrets.Env{})}}
	if v, err := r.inboxSetting(context.Background(), "SAX_TEST_MAILTRAP_ACCOUNT"); err != nil || v != "12345678" {
		t.Fatalf("%q %v", v, err)
	}
	if v, err := r.inboxSetting(context.Background(), "SAX_TEST_UNSET_SETTING"); err != nil || v != "" {
		t.Fatalf("unset: %q %v", v, err)
	}
	if _, err := r.inboxSecret(context.Background(), "SAX_TEST_MAILTRAP_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if got := string(r.redact([]byte("account 12345678 token 0123456789abcdef0123456789abcdef"))); got == "account 12345678 token 0123456789abcdef0123456789abcdef" ||
		!strings.Contains(got, "account 12345678") {
		t.Fatalf("redacted %q", got)
	}
}
