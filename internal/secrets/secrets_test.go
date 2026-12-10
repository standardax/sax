package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	ok := []string{"ACME_KEY", "_x1"}
	for _, r := range ok {
		if err := Check(r); err != nil {
			t.Errorf("%s: %v", r, err)
		}
	}
	bad := []string{"", "1ABC", "has space", "s3://bucket/key", "awssm://"}
	for _, r := range bad {
		if err := Check(r); err == nil {
			t.Errorf("%s: want an error", r)
		}
	}
	for _, r := range []string{"awssm://prod/key", "azkv://vault/secret", "vault://secret/data/x#key"} {
		err := Check(r)
		if !errors.Is(err, ErrRefused) {
			t.Errorf("%s: want a refusal, got %v", r, err)
		}
	}
}

func TestRefusedSchemesAreRefusedAtResolve(t *testing.T) {
	_, err := Default().Resolve(context.Background(), []string{"awssm://prod/key"})
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("got %v", err)
	}
}

// A value that isn't a reference (most often the secret itself, given by mistake) is never quoted
// in the error, nor is an unknown scheme's whole reference (a connection string's password).
func TestCheckNeverQuotesTheValue(t *testing.T) {
	for _, v := range []string{"ak-SECRETVALUE0123456789", "sk_live/SECRETVALUE0123456789", "postgres://u:SECRETVALUE0123456789@db/x"} {
		err := Check(v)
		if err == nil {
			t.Fatalf("%s: no error", v)
		}
		if strings.Contains(err.Error(), "SECRETVALUE") {
			t.Errorf("the error quotes the value: %v", err)
		}
	}
}
