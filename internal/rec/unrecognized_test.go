package rec

import "testing"

// Each unregistered secret-looking value is one warning: its place, length and classes, what clears it, never a byte of
// the value.
func TestUnregisteredWarning(t *testing.T) {
	for _, tc := range []struct {
		u    UnrecognizedSecret
		want string
	}{
		{UnrecognizedSecret{Where: "field", Name: "token", Host: "api.example.test", Length: 193, Classes: "letters, digits"},
			"field `token` on api.example.test held an unregistered secret-looking value (193 characters: letters, digits): " +
				"register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret"},
		{UnrecognizedSecret{Where: "query", Name: "sig", Host: "api.example.test", Length: 40},
			"query parameter `sig` on api.example.test held an unregistered secret-looking value (40 characters): " +
				"register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret"},
		{UnrecognizedSecret{Where: "header", Name: "x-session"},
			"header `x-session` held an unregistered secret-looking value (0 characters): " +
				"register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret"},
	} {
		if got := tc.u.Warning(); got != tc.want {
			t.Errorf("%+v:\n got %q\nwant %q", tc.u, got, tc.want)
		}
	}
}
