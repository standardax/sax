package cli

import (
	"errors"
	"fmt"
	"testing"

	"github.com/standardax/sax/internal/measure"
)

// A spend cap's stop alone exits 3, as a refusal for cost does; a run not made exits 1.
func TestExitCodeCapStopped(t *testing.T) {
	for err, want := range map[error]int{
		&measure.CapStopped{Err: errors.New("stopped")}:                            3,
		fmt.Errorf("wrapped: %w", &measure.CapStopped{Err: errors.New("stopped")}): 3,
		&measure.CostRefused{EstimateUSD: 2, MaxUSD: 1}:                            3,
		measure.Failed(errors.New("not made")):                                     1,
	} {
		if got := ExitCode(err); got != want {
			t.Errorf("%v: exit %d, want %d", err, got, want)
		}
	}
}
