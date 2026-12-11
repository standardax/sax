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

// Undecided runs alone exit 1, Main's contract; 4 only when UndecidedExitEnv asks (sax-check's
// steps). Any other failure exits 1 either way.
func TestExitCodeUndecided(t *testing.T) {
	undecided := &measure.RunFailed{Err: errors.New("undecided"), Undecided: true}
	notMade := measure.Failed(errors.New("not made"))
	t.Setenv(UndecidedExitEnv, "")
	if got := ExitCode(undecided); got != 1 {
		t.Errorf("undecided without %s: exit %d, want 1", UndecidedExitEnv, got)
	}
	t.Setenv(UndecidedExitEnv, "4")
	if got := ExitCode(undecided); got != 4 {
		t.Errorf("undecided with %s=4: exit %d, want 4", UndecidedExitEnv, got)
	}
	if got := ExitCode(fmt.Errorf("wrapped: %w", undecided)); got != 4 {
		t.Errorf("wrapped undecided: exit %d, want 4", got)
	}
	if got := ExitCode(notMade); got != 1 {
		t.Errorf("not made with %s=4: exit %d, want 1", UndecidedExitEnv, got)
	}
}
