package gcp

import (
	"testing"

	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/store"
)

// Importing the package registers gcpsm://, gs:// run storage and gs:// leases.
func TestIntegrationRegisters(t *testing.T) {
	if !secrets.Registered("gcpsm") || secrets.Check("gcpsm://my-project/k") != nil {
		t.Error("gcpsm:// isn't registered")
	}
	if s, err := store.Open("gs://bkt/prefix"); err != nil || s.Name() != "gs://bkt/prefix" {
		t.Errorf("gs:// storage: %v", err)
	}
	if _, err := lock.Open("gs://bkt/prefix"); err != nil {
		t.Errorf("gs:// leases: %v", err)
	}
}
