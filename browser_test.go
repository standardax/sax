package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runner"
)

// {{browser}} is World.Browser's websocket, in wordings and World.Env; without a browser it's an
// error. A browser is supported; a person still isn't.
func TestBrowserTemplate(t *testing.T) {
	w := World{Browser: true, Env: map[string]string{"PW": "{{browser}}"}}
	got, err := renderTemplate("w", "open {{browser}}", templateFuncs("r", nil, nil, browserWS(w)), nil)
	if err != nil || got != "open "+runner.BrowserWS {
		t.Errorf("wording %q, %v", got, err)
	}
	env, err := renderEnv(w, "r", nil)
	if err != nil || env["PW"] != runner.BrowserWS {
		t.Errorf("World.Env %v, %v", env, err)
	}
	if _, err := renderTemplate("w", "{{browser}}", templateFuncs("r", nil, nil, browserWS(World{})), nil); err == nil ||
		!strings.Contains(err.Error(), "no World.Browser") {
		t.Errorf("without a browser: %v", err)
	}
	c := supportedCase()
	c.World.Browser = true
	if m := unsupported(c); len(m) > 0 {
		t.Errorf("unsupported %v", m)
	}
	c.World.Person = &Person{}
	if m := strings.Join(unsupported(c), ", "); !strings.Contains(m, "a simulated person") {
		t.Errorf("unsupported %v", m)
	}
}
