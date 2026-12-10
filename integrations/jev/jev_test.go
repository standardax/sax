package jev

import (
	"testing"

	"github.com/standardax/sax/internal/llm"
)

// Importing the package registers the jev judge.
func TestIntegrationRegisters(t *testing.T) {
	if !llm.Registered(llm.Jev) || llm.CheckProvider(llm.Jev) != nil {
		t.Error("jev isn't registered")
	}
}
