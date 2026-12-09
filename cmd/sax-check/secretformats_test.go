package main

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/detect"
)

// secret_formats and not_secrets are validated with vendor.json: a format that could take a command is refused, as
// is a scope (in, host) not supported yet; a credential whose shape no format knows gets a warning.
func TestVendorSecretFormats(t *testing.T) {
	load := func() *Config {
		c, err := LoadConfig("../../examples/check/vendor.json")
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
		{[]detect.Format{{Name: "scoped", Pattern: `ak_[a-z0-9]{20}`, Host: "api.acme.example"}}, nil, "aren't supported yet"},
		{nil, []detect.NotSecret{{In: []string{"header:X-Trace-Token"}}}, "aren't supported yet"},
		{[]detect.Format{{Name: "a", Pattern: `ak_[a-z0-9]{20}`}, {Name: "a", Pattern: `bk_[a-z0-9]{20}`}}, nil, "a second format"},
	} {
		c := load()
		c.SecretFormats, c.NotSecrets = tc.formats, tc.not
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v %+v: %v", tc.formats, tc.not, err)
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
