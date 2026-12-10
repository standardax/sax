package claudecode

import (
	"testing"

	"github.com/standardax/sax/internal/harness/harnesstest"
)

// The harness keeps the contract every harness keeps for the runner (harnesstest).
func TestHarnessContract(t *testing.T) {
	harnesstest.Run(t, "claude-code", harnesstest.Fixtures{Dir: "testdata"})
}
