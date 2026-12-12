package redact

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// An unregistered secret-looking value in a slot of the API's response is a finding (the warning) and its slot's
// marker. Registering its shape in secret_formats redacts it as the format's, wherever it is, and clears the finding;
// a not_secrets entry spares it and clears the finding; a configured real value and a built-in format's match stay
// redacted as before and are never findings.
func TestUnregisteredSecretClearedByRegistering(t *testing.T) {
	tok := "zq" + strings.Repeat("Ab3Cd5Ef7Gh9Jk2Lm4Np6Qr8", 2) // random-looking, matches no built-in format
	body := `{"token":"` + tok + `","note":"copy ` + tok + `"}`
	at := detect.Position{Where: detect.Body, Host: "api.example.test", Loud: true}
	red := func(c detect.Config, sets ...Set) (string, []detect.Finding) {
		t.Helper()
		r := New(sets, Options{Formats: true, Registered: c.Detector(), NotSecrets: c.NotSecretPatterns(), Slots: c.Slots(nil)})
		return r.AtFindings(body, at)
	}

	got, fs := red(detect.Config{})
	if len(fs) != 1 || fs[0].Name != "token" || fs[0].Length != len(tok) {
		t.Fatalf("unregistered: findings %+v", fs)
	}
	if want := `{"token":"[redacted unrecognized/token]","note":"copy ` + tok + `"}`; got != want {
		t.Errorf("unregistered: only its slot is redacted, the echo stays as it is: %s", got)
	}

	reg := detect.Config{Formats: []detect.Format{{Name: "session", Pattern: "zqAb3[A-Za-z0-9]{45}"}}}
	got, fs = red(reg)
	if len(fs) != 0 || strings.Contains(got, tok) || strings.Count(got, "[redacted format/session]") != 2 {
		t.Errorf("registered: findings %+v, %s", fs, got)
	}

	for name, c := range map[string]detect.Config{
		"not_secrets slot":    {NotSecrets: []detect.NotSecret{{In: []string{"field:token"}}}},
		"not_secrets pattern": {NotSecrets: []detect.NotSecret{{Pattern: "zqAb3[A-Za-z0-9]{45}"}}},
	} {
		got, fs := red(c)
		if len(fs) != 0 || got != body {
			t.Errorf("%s: findings %+v, %s", name, fs, got)
		}
	}

	// A configured real value: redacted by value everywhere, never a finding.
	got, fs = red(detect.Config{}, Set{{Value: tok, To: Marker("key", "")}})
	if len(fs) != 0 || strings.Contains(got, tok) {
		t.Errorf("real value: findings %+v, %s", fs, got)
	}
	// A built-in format's match in the slot: redacted as the format, never a finding.
	pem := "sk-proj-" + strings.Repeat("Ab3Cd5Ef7Gh9", 4)
	r := New(nil, Options{Formats: true, Slots: detect.Config{}.Slots(nil)})
	if got, fs := r.AtFindings(`{"token":"`+pem+`"}`, at); len(fs) != 0 || strings.Contains(got, pem) {
		t.Errorf("built-in: findings %+v, %s", fs, got)
	}
}
