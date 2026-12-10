package inbox

import (
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/optin"
)

// An inbox provider an unlinked integration provides is refused with its import, and -inbox's help
// names it.
func TestUnlinkedInboxProvider(t *testing.T) {
	unlinked["sxunlinked"] = "sxpkg"
	t.Cleanup(func() { delete(unlinked, "sxunlinked") })
	if _, _, err := Lookup("sxunlinked?x=1"); !errors.Is(err, optin.ErrUnlinked) || !strings.Contains(err.Error(), "the inbox provider sxunlinked needs the sxpkg integration") {
		t.Errorf("%v", err)
	}
	if u := Usage(); !strings.Contains(u, "mailpit") || !strings.Contains(u, "sxunlinked with integrations/sxpkg") {
		t.Errorf("usage %q", u)
	}
}
