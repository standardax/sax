package checks

import (
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// checks' copy of the response refusals' kinds is rec's: every kind rec.RefusedResponseKind holds,
// and no other.
func TestResponseRefusalsMatchRec(t *testing.T) {
	n := 0
	for _, k := range rec.RefusedKinds {
		in := false
		for _, r := range responseRefusals {
			in = in || r == k
		}
		if in != rec.RefusedResponseKind(k) {
			t.Errorf("%q: in checks' list %v, a response refusal to rec %v", k, in, rec.RefusedResponseKind(k))
		}
		if in {
			n++
		}
	}
	if n != len(responseRefusals) {
		t.Errorf("checks lists %d response refusals, rec knows %d of them", len(responseRefusals), n)
	}
}
