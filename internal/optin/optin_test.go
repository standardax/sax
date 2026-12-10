package optin

import (
	"errors"
	"testing"
)

func TestErrorAndUsage(t *testing.T) {
	err := error(&Error{What: "gcpsm://", Package: "gcp"})
	if want := `gcpsm:// needs the gcp integration: add import _ "github.com/standardax/sax/integrations/gcp" to your suite's main`; err.Error() != want || !errors.Is(err, ErrUnlinked) {
		t.Errorf("%q", err)
	}
	linked := func(n string) bool { return n == "a" }
	for _, tc := range []struct {
		linked []string
		want   string
	}{
		{[]string{"local"}, "local; b:// with integrations/pb, c:// with integrations/pc"},
		{[]string{"local", "x", "y"}, "local, x or y; b:// with integrations/pb, c:// with integrations/pc"},
	} {
		if got := Usage(tc.linked, map[string]string{"a": "pa", "b": "pb", "c": "pc"}, linked, "://"); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}
