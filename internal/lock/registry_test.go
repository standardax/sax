package lock

import (
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/optin"
)

// A scheme registered twice panics; an unlinked integration's scheme is refused with its import,
// and -locks's help names it.
func TestLockRegistry(t *testing.T) {
	Register(Def{Scheme: "sxtest", Usage: "sxtest://x", Open: func(string) (Locker, error) { return Local{}, nil }})
	t.Cleanup(func() { Unregister("sxtest") })
	if l, err := Open("sxtest://x"); err != nil || l == nil || !Registered("sxtest") || !strings.Contains(Usage(), "sxtest://x") {
		t.Errorf("%v %v %q", l, err, Usage())
	}
	unlinked["sxunlinked"] = "sxpkg"
	t.Cleanup(func() { delete(unlinked, "sxunlinked") })
	if _, err := Open("sxunlinked://b/p"); !errors.Is(err, optin.ErrUnlinked) || !strings.Contains(err.Error(), "locks sxunlinked:// needs the sxpkg integration") {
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
	Register(Def{Scheme: "sxtest", Open: func(string) (Locker, error) { return nil, nil }})
}

func TestOpen(t *testing.T) {
	if l, err := Open(""); err != nil || l.(Local).Dir != "" || l.(Local).Waiting != nil {
		t.Fatalf("%v %v", l, err)
	}
	if _, err := Open("s3://b/p"); err == nil {
		t.Fatal("s3 is refused")
	}
}
