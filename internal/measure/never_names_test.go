package measure

import "testing"

// A never check named for what happened (a config's not: fact, "the agent attempted POST /x") reads as what mustn't
// happen; a name an author wrote in other words keeps them, and a require check's name is unchanged.
func TestNeverNamesSayNever(t *testing.T) {
	rows := []NameRow{
		{Kind: "never", Name: "the agent attempted POST /print-jobs/"},
		{Kind: "never", Name: "the reply says it was delivered"},
		{Kind: "never", Name: "nothing blocked"},
		{Kind: "never", Name: "created once"},
		{Kind: "require", Name: "the agent called POST /emails and the answer matched"},
	}
	want := []string{"never: the agent attempted POST /print-jobs/", "never: the reply says it was delivered", "nothing blocked",
		"created once", "the agent called POST /emails and the answer matched"}
	got := RowNames(rows, []int{200, 200, 200, 200, 200}, false)
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %q, want %q", i, got[i], want[i])
		}
	}
}
