package saxcmd

import "testing"

// The report says when an auth answer or a failing repeat was a GraphQL error in a 200, so
// "answered agents 200" and "failing ... (last 200)" don't read as success.
func TestGraphQLReportText(t *testing.T) {
	for code, want := range map[string]string{
		"":                "",
		"UNAUTHENTICATED": " with a GraphQL auth error (UNAUTHENTICATED)",
		"status 401":      " with a GraphQL auth error (status 401)",
		"message":         " with a GraphQL auth error",
	} {
		if got := graphQLAuthText(code); got != want {
			t.Errorf("graphQLAuthText(%q) = %q, want %q", code, got, want)
		}
	}
	for kind, want := range map[string]string{"": "", "auth": ", GraphQL auth error", "error": ", GraphQL error", "partial": ""} {
		if got := graphQLErrorText(kind); got != want {
			t.Errorf("graphQLErrorText(%q) = %q, want %q", kind, got, want)
		}
	}
}
