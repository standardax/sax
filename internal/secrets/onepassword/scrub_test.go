package onepassword

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/secrets"
)

// When op item edit fails echoing the item it was handed, the error holds none of the item's
// values (notes, URLs with a password, each line of a multi-line note on its own, a number) nor the new
// one, and still names the item's labels.
func TestOnePasswordErrorScrubsTheWholeItem(t *testing.T) {
	dir := t.TempDir()
	item := `{"id":"abc123","title":"T","notesPlain":"first NOTESECRETxyz9\nsecond NOTELINEabc7","urls":[{"href":"https://u:URLPASSqq55@app.example"}],` +
		`"fields":[{"id":"f1","label":"token","value":"OLDSECRETabc123"},{"id":"f2","label":"pin","value":"PWSECRETqq77"},{"id":"f3","label":"n","value":73914862}]}`
	script := "#!/bin/sh\nif [ \"$2\" = get ]; then printf '%s\\n' '" + item + "'; exit 0; fi\n" +
		"if [ \"$2\" = edit ]; then echo 'token:' >&2; cat >&2; echo 'second NOTELINEabc7' >&2; exit 1; fi\nexit 3\n"
	bin := filepath.Join(dir, "op")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := secrets.NewResolver(&OnePassword{Bin: bin}).Write(context.Background(), "op://V/T/token", "NEWSECRETzz8899")
	if err == nil {
		t.Fatal("a failed edit succeeded")
	}
	for _, s := range []string{"NEWSECRETzz8899", "OLDSECRETabc123", "PWSECRETqq77", "NOTESECRETxyz9", "NOTELINEabc7", "URLPASSqq55", "73914862"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the error holds %s: %v", s, err)
		}
	}
	if !strings.Contains(err.Error(), "token:") {
		t.Errorf("a label was scrubbed: %v", err)
	}
}
