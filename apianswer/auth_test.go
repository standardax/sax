package apianswer

import "testing"

// Moving the readers out of checks changed no answer (a renamed literal once broke "succeeded").
func TestAuthRejectionShaped(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"message":"Invalid API key"}`, true},
		{`{"status":"succeeded","message":"Invalid API key"}`, false},
		{`{"status":"success","message":"Invalid API key"}`, false},
		{`{"ok":true,"message":"Invalid API key"}`, false},
		{`{"error":{"message":"Unauthorized"}}`, true},
		{`{"code":401,"message":"nope"}`, true},
		{`{"data":{"id":1},"message":"Invalid API key"}`, false},
		{`{"jsonrpc":"2.0","id":1,"error":{"message":"Invalid API key"}}`, false},
	} {
		if got := AuthRejectionShaped([]byte(c.body)); got != c.want {
			t.Errorf("%s: %v, want %v", c.body, got, c.want)
		}
	}
}
