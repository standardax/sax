package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/optin"
)

// A scheme registered twice panics; an unlinked integration's scheme is refused with its import,
// and -store's help names it.
func TestStoreRegistry(t *testing.T) {
	Register(Def{Scheme: "sxtest", Usage: "sxtest://x", Open: func(string) (Store, error) { return Local{}, nil }})
	t.Cleanup(func() { Unregister("sxtest") })
	if st, err := Open("sxtest://x"); err != nil || st.Name() != "local" || !Registered("sxtest") || !strings.Contains(Usage(), "sxtest://x") {
		t.Errorf("%v %v %q", st, err, Usage())
	}
	unlinked["sxunlinked"] = "sxpkg"
	t.Cleanup(func() { delete(unlinked, "sxunlinked") })
	if _, err := Open("sxunlinked://b/p"); !errors.Is(err, optin.ErrUnlinked) || !strings.Contains(err.Error(), "run storage sxunlinked:// needs the sxpkg integration") {
		t.Errorf("%v", err)
	}
	if !strings.Contains(Usage(), "sxunlinked:// with integrations/sxpkg") {
		t.Errorf("usage %q", Usage())
	}
	defer func() {
		if recover() == nil {
			t.Error("a second registration didn't panic")
		}
	}()
	Register(Def{Scheme: "sxtest", Open: func(string) (Store, error) { return nil, nil }})
}
