package inbox

import (
	"testing"
)

// A driver name registered twice panics rather than replacing the first silently.
func TestRegisterTwicePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	Register(Mailpit{})
}
