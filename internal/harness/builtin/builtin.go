// Package builtin registers sax's harnesses: importing it links every driver, each registering its
// Def from its init (harness.Register), and the reference scripts' entry.
package builtin

import (
	"github.com/standardax/sax/internal/harness"
	_ "github.com/standardax/sax/internal/harness/agy"
	_ "github.com/standardax/sax/internal/harness/chat"
	_ "github.com/standardax/sax/internal/harness/claudecode"
	_ "github.com/standardax/sax/internal/harness/codex"
	_ "github.com/standardax/sax/internal/harness/cursor"
	_ "github.com/standardax/sax/internal/harness/opencode"
	_ "github.com/standardax/sax/internal/harness/pi"
)

// The reference scripts (a case's Reference) are played by the runner, chosen by Spec.Reference:
// not an agent a run may name, but a harness name a record and a manifest's VerifiedBy carry.
func init() {
	harness.Register(harness.Def{Name: harness.Reference, Rank: 100})
}
