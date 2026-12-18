package proxy

import (
	"net/http"
	"os"
	"testing"
)

// Once the host's file was seen, one caught missing (docker cp replacing it) is never read as
// nothing spent: an exhausted cap stays closed.
func TestHostFileMissingFailsClosed(t *testing.T) {
	e, hostFile := gradeEnv(t, nil)
	writeHost(t, hostFile, HostSpend{USD: 0.8})
	if got := e.send("/send"); got != http.StatusPaymentRequired {
		t.Fatalf("with the host's $0.80 spent: %d", got)
	}
	if err := os.Remove(hostFile); err != nil {
		t.Fatal(err)
	}
	if got := e.send("/send"); got != http.StatusPaymentRequired {
		t.Errorf("with the host's file missing after it was seen: %d, want 402", got)
	}
}

// Before the host's file was ever written there's nothing of the host's: the agent's cap is whole.
func TestHostFileNeverWritten(t *testing.T) {
	e, _ := gradeEnv(t, nil)
	if got := e.send("/send"); got != http.StatusOK {
		t.Errorf("no host file yet: %d", got)
	}
}

// With grading's own cap, what the host's verify reads spent (HostSpend.USD) counts against the
// agent's cap, never grading's; Grader.Client's spend (GradeUSD) counts against grading's alone
// .
func TestHostSpendSidesApart(t *testing.T) {
	e, hostFile := gradeEnv(t, nil)
	writeHost(t, hostFile, HostSpend{USD: 0.3})
	for i, want := range []int{200, 402} { // $0.50 left of the agent's $0.80
		if got := e.send("/send"); got != want {
			t.Fatalf("the agent's send %d: %d, want %d", i, got, want)
		}
	}
	writeHost(t, hostFile, HostSpend{USD: 0.3, Grading: true})
	if got := e.send("/send"); got != http.StatusOK {
		t.Fatalf("grading's first send, the verify reads' spend not on its cap: %d", got)
	}
	writeHost(t, hostFile, HostSpend{USD: 0.3, Grading: true, GradeUSD: 0.4})
	if got := e.send("/send"); got != http.StatusPaymentRequired {
		t.Errorf("grading's send past Grader.Client's: %d, want 402", got)
	}
}
