package mailtrap

import (
	"testing"

	"github.com/standardax/sax/internal/inbox"
)

// Importing the package registers the mailtrap inbox provider.
func TestIntegrationRegisters(t *testing.T) {
	if _, _, err := inbox.Lookup("mailtrap"); err != nil || !inbox.Registered("mailtrap") {
		t.Errorf("mailtrap isn't registered: %v", err)
	}
}
