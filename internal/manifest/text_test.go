package manifest

import "testing"

// Grading's own vendor allowance is named beside the agent's cap, and an agent without one reads
// as uncapped, not as capped at grading's allowance.
func TestCapsLineGradeVendor(t *testing.T) {
	g := marksFor(false)
	for _, tc := range []struct {
		l    LimitSpec
		want string
	}{
		{LimitSpec{VendorUSD: 0.6, GradeVendorUSD: 0.07}, "no turn, spend or time cap · vendor $0.60, $0.07 for grading"},
		{LimitSpec{GradeVendorUSD: 0.07}, "no turn, spend or time cap · vendor uncapped, $0.07 for grading"},
		{LimitSpec{VendorUSD: 0.6}, "no turn, spend or time cap · vendor $0.60"},
	} {
		if got := capsLine(&tc.l, g); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.l, got, tc.want)
		}
	}
}
