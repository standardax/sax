package saxconfig

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
)

// A config suite's keyless run needs no credential's secret: with its variable unset, the run
// gets past reading its secrets to the sandbox's launch, whose proxy holds the credential's
// placeholder (in its require_prefix shape) and no value. Keyed, the same run is refused first.
func TestKeylessConfigRunNeedsNoSecret(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_CONFIG_UNSET_KEY", "") // restored after the test
	os.Unsetenv("SAX_TEST_CONFIG_UNSET_KEY")
	c, err := Parse([]byte(`{
	  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
	  "credentials": [{"name": "token", "secrets": {"token": "SAX_TEST_CONFIG_UNSET_KEY"}, "agent_env": {"token": "ACME_TOKEN"},
	     "placement": {"token": ["header:Authorization"]}, "scope": ["api.mail.example/*"], "require_prefix": {"token": "tk_test_"}}],
	  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]}]
	}`), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	launched := errors.New("stand-in: not launched")
	var configs []proxy.Config
	old := cli.TestHooks.Launcher
	cli.TestHooks.Launcher = &runner.Launcher{Start: func(_ context.Context, l runner.Launch) (runner.Started, error) {
		var cfg proxy.Config
		if err := json.Unmarshal(l.ProxyConfig, &cfg); err != nil {
			return runner.Started{}, err
		}
		configs = append(configs, cfg)
		return runner.Started{}, launched
	}}
	t.Cleanup(func() { cli.TestHooks.Launcher = old })

	cli.Main([]string{"run", "-case", "use/x", "-run-dir", t.TempDir(), "-keyless"}, saxhook.Suite(c.Suite))
	if len(configs) != 1 || len(configs[0].Keyless) != 1 {
		t.Fatalf("the keyless run didn't reach the launch with its credential keyless: %+v", configs)
	}
	if ph := configs[0].Keyless[0].Placeholders; len(ph) != 1 || !strings.HasPrefix(ph[0], "tk_test_") {
		t.Errorf("placeholders %q, want one in require_prefix's shape", ph)
	}
	for _, pc := range configs[0].Credentials {
		if pc.Name == "token" {
			t.Error("the proxy holds the keyless credential")
		}
	}

	if code := cli.Main([]string{"run", "-case", "use/x", "-run-dir", t.TempDir()}, saxhook.Suite(c.Suite)); code != 2 || len(configs) != 1 {
		t.Errorf("keyed with the secret unset: exit %d, %d launches; want 2 before any launch", code, len(configs))
	}
}
