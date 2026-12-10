package onepassword

import (
	"testing"

	"github.com/standardax/sax/internal/secrets"
)

// Importing the package registers op://.
func TestIntegrationRegisters(t *testing.T) {
	if !secrets.Registered("op") || secrets.Check("op://Vault/Item/field") != nil {
		t.Error("op:// isn't registered")
	}
}
