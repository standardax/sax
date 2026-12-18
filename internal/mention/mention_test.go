package mention

import "testing"

// A term matches case-folded on word boundaries, separator runs alike; an empty or
// separator-only term matches nothing (it would match any reply with a space).
func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		text, term string
		want       bool
	}{
		{"Your order ORD-42 shipped", "ord 42", true},
		{"Your order ord_42 shipped", "ORD-42", true},
		{"Your order XORD-42 shipped", "ord-42", false},
		{"Plan: Pro Monthly.", "pro monthly", true},
		{"approval", "pro", false},
		{"any reply with a space", "-", false},
		{"any reply with a space", "_", false},
		{"any reply with a space", "   ", false},
		{"any reply", "", false},
		{"cost $5.00 today", "$5.00", true},
	} {
		if got := Match(tc.text, tc.term); got != tc.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tc.text, tc.term, got, tc.want)
		}
	}
}
