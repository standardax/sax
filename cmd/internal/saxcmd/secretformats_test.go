package saxcmd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/saxhook"
)

// secret_formats and not_secrets are validated with vendor.json: a format that could take a command is refused, as
// is a not_secrets entry naming where the key goes; scopes (in, host) are accepted; a credential whose shape no
// format knows gets a warning.
func TestVendorSecretFormats(t *testing.T) {
	load := func() *Config {
		c, err := LoadConfig("../../../examples/check/vendor.json")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := load()
	if err := c.Validate(); err != nil {
		t.Fatalf("the example: %v", err)
	}
	if w := c.KeyShapeWarnings(); len(w) != 0 {
		t.Errorf("the example's key is registered, yet: %v", w)
	}
	for _, tc := range []struct {
		formats []detect.Format
		not     []detect.NotSecret
		want    string
	}{
		{[]detect.Format{{Name: "greedy", Pattern: `sk-\S+`}}, nil, `secret format "greedy"`},
		{nil, []detect.NotSecret{{In: []string{"header:Authorization"}}}, "always holds a credential"},
		{nil, []detect.NotSecret{{In: []string{"header:X-Env-Token"}, Host: "api.acme.example"}, {In: []string{"env:X_TOKEN"}, Host: "api.acme.example"}}, "header:, field: or query:"},
		{[]detect.Format{{Name: "a", Pattern: `ak_[a-z0-9]{20}`}, {Name: "a", Pattern: `bk_[a-z0-9]{20}`}}, nil, "a second format"},
	} {
		c := load()
		c.SecretFormats, c.NotSecrets = tc.formats, tc.not
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v %+v: %v", tc.formats, tc.not, err)
		}
	}
	c = load()
	c.SecretFormats = append(c.SecretFormats, detect.Format{Name: "scoped", Pattern: `ak_[a-z0-9]{20}`, Host: "api.acme.example"})
	c.NotSecrets = []detect.NotSecret{{In: []string{"header:X-Trace-Token"}}}
	if err := c.Validate(); err != nil {
		t.Errorf("scopes refused: %v", err)
	}
	if pl := c.KeyPlacement(); len(pl) > 0 {
		c.NotSecrets = []detect.NotSecret{{In: []string{strings.Replace(strings.Replace(pl[0], "body:", "field:", 1), "basic:user", "header:authorization", 1)}}}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "always holds") {
			t.Errorf("a not_secrets entry naming the key's placement %q: %v", pl[0], err)
		}
	}
	c = load()
	c.SecretFormats = nil
	if w := c.KeyShapeWarnings(); len(w) != 1 || !strings.Contains(w[0], "your key's shape is unknown") || strings.Contains(w[0], "acme_sk_0123") {
		t.Errorf("warnings %v", w)
	}
	c.Credential.Example, c.Credential.KeyPrefix = "", ""
	if w := c.KeyShapeWarnings(); len(w) != 0 {
		t.Errorf("no shape given, yet: %v", w)
	}
}

// The suite sax-check builds keeps each format's and not_secrets entry's scope (in, host): dropped, a scoped format
// would apply everywhere (or fail its validator) and a slot entry would be refused.
func TestSuiteKeepsFormatScopes(t *testing.T) {
	c, err := LoadConfig("../../../examples/check/vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	c.SecretFormats = append(c.SecretFormats,
		detect.Format{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`, Host: "hooks.acme.example"},
		detect.Format{Name: "session", Pattern: `[A-Za-z0-9]{48}`, In: []string{"header:X-Session"}})
	c.NotSecrets = []detect.NotSecret{{In: []string{"field:upload_token"}, Host: "uploads.acme.example"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := saxhook.Suite(buildSuite(c, "../../../examples/check", ".", modeKeyed)).Formats
	if want := c.formats(); !reflect.DeepEqual(got, want) {
		t.Errorf("suite formats\n got %+v\nwant %+v", got, want)
	}
}
