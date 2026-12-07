package sax

import (
	"testing"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/inbox/mailtrap"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/llm/jev"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/secrets/gcpsm"
	"github.com/standardax/sax/internal/secrets/onepassword"
)

// linkOnePassword links the 1Password integration for one test, as a suite's blank import does:
// the root test binary links none (it is TestCLIGolden's child too).
func linkOnePassword(t *testing.T) {
	t.Helper()
	if secrets.Registered("op") {
		return
	}
	onepassword.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("op") })
}

// linkGCPSM links the gcp integration's Secret Manager source for one test, as a suite's blank
// import does.
func linkGCPSM(t *testing.T) {
	t.Helper()
	if secrets.Registered("gcpsm") {
		return
	}
	gcpsm.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("gcpsm") })
}

// linkJev links the jev integration's judge for one test, as a suite's blank import does.
func linkJev(t *testing.T) {
	t.Helper()
	if llm.Registered(llm.Jev) {
		return
	}
	jev.Register()
	t.Cleanup(func() { llm.Unregister(llm.Jev) })
}

// linkMailtrap links the mailtrap integration's inbox provider for one test, as a suite's blank
// import does.
func linkMailtrap(t *testing.T) {
	t.Helper()
	if inbox.Registered("mailtrap") {
		return
	}
	mailtrap.Register()
	t.Cleanup(func() { inbox.Unregister("mailtrap") })
}
