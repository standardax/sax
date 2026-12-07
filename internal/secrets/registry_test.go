package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/optin"
)

type fixedSource struct{ scheme, value string }

func (f fixedSource) Scheme() string { return f.scheme }

func (f fixedSource) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range refs {
		out[r] = f.value
	}
	return out, nil
}

func registerTestScheme(t *testing.T, name, value string) {
	t.Helper()
	RegisterScheme(name, SchemeDef{Check: func(string) error { return nil }, Source: func() Source { return fixedSource{name, value} },
		Canonical: func(ref string) string { return strings.TrimSuffix(ref, "/latest") }})
	t.Cleanup(func() { UnregisterScheme(name) })
}

// A scheme registered twice panics; Registered and Canonical follow the registry.
func TestRegisterSchemeTwicePanics(t *testing.T) {
	registerTestScheme(t, "sxtest", "v")
	if !Registered("sxtest") || Canonical("sxtest://a/latest") != "sxtest://a" || Canonical("nope://a/latest") != "nope://a/latest" {
		t.Error("the registered scheme isn't used")
	}
	defer func() {
		if recover() == nil {
			t.Error("a second registration didn't panic")
		}
	}()
	RegisterScheme("sxtest", SchemeDef{Check: func(string) error { return nil }, Source: func() Source { return fixedSource{} }})
}

// The process's resolver takes a scheme registered after it was made, keeping its cache, and
// loses it when it's unregistered.
func TestDefaultTakesALaterScheme(t *testing.T) {
	d := Default()
	registerTestScheme(t, "sxlater", "later-value")
	if Default() != d {
		t.Fatal("Default made a new resolver")
	}
	if v, err := d.Get(context.Background(), "sxlater://x"); err != nil || v != "later-value" {
		t.Fatalf("%q %v", v, err)
	}
	UnregisterScheme("sxlater")
	RegisterScheme("sxlater", SchemeDef{Check: func(string) error { return nil }, Source: func() Source { return fixedSource{"sxlater", "other"} }})
	if v, _ := d.Get(context.Background(), "sxlater://x"); v != "later-value" {
		t.Errorf("the cache was lost: %q", v)
	}
}

// A scheme an unlinked integration provides is refused offline with the import that links it.
func TestUnlinkedSchemeNamesItsImport(t *testing.T) {
	unlinkedSchemes["sxunlinked"] = "sxpkg"
	t.Cleanup(func() { delete(unlinkedSchemes, "sxunlinked") })
	err := Check("sxunlinked://a/b")
	if !errors.Is(err, optin.ErrUnlinked) || !strings.Contains(err.Error(), `sxunlinked:// needs the sxpkg integration: add import _ "github.com/standardax/sax/integrations/sxpkg" to your suite's main`) {
		t.Errorf("%v", err)
	}
	if _, err := NewResolver(Env{}).Resolve(context.Background(), []string{"sxunlinked://a/b"}); !errors.Is(err, optin.ErrUnlinked) {
		t.Errorf("Resolve: %v", err)
	}
}
