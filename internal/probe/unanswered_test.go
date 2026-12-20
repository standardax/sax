package probe

import "testing"

// A rate limit or a request timeout settles nothing about a page: unanswered, as a 5xx is; a 404
// is an answer (the file isn't there).
func TestRateLimitIsUnanswered(t *testing.T) {
	for status, want := range map[int]bool{429: true, 408: true, 503: true, 404: false, 200: false} {
		if got := unanswered(&Response{Status: status}); got != want {
			t.Errorf("%d: unanswered %v, want %v", status, got, want)
		}
	}
}
