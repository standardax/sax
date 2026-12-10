package agy

import (
	"testing"

	"github.com/standardax/sax/internal/harness/harnesstest"
)

// The harness keeps the contract every harness keeps for the runner (harnesstest).
func TestHarnessContract(t *testing.T) {
	harnesstest.Run(t, "agy", harnesstest.Fixtures{Dir: "testdata", Skip: []string{"transcript_full.jsonl"}})
}
