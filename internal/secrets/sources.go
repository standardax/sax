package secrets

import (
	"context"
	"os"
)

// Env resolves variable names from the process's environment: the default, and today's behavior.
type Env struct{}

// Scheme is "", for variable names.
func (Env) Scheme() string { return "" }

// ResolveBatch reads each variable now; an unset or empty one is absent.
func (Env) ResolveBatch(_ context.Context, refs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range refs {
		if v := os.Getenv(r); v != "" {
			out[r] = v
		}
	}
	return out, nil
}
