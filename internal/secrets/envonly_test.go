package secrets

import (
	"context"
	"testing"
)

// EnvOnly leaves a reference it can't read unresolved, a malformed bare one included, and still
// resolves the others: one slip never empties a redaction's second layer.
func TestEnvOnlySkipsMalformedRefs(t *testing.T) {
	t.Setenv("SAX_TEST_ENVONLY_KEY", "a-real-value-123")
	got, err := EnvOnly().Resolve(context.Background(), []string{"not a name!", "op://v/i/f", "SAX_TEST_ENVONLY_KEY"})
	if err != nil || got["SAX_TEST_ENVONLY_KEY"] != "a-real-value-123" || len(got) != 1 {
		t.Errorf("%v %v", got, err)
	}
	if _, err := NewResolver(Env{}).Resolve(context.Background(), []string{"not a name!"}); err == nil {
		t.Error("a resolver that isn't EnvOnly accepted a malformed reference")
	}
}
