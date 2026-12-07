package sax

import (
	"strings"
	"testing"
)

// A requirement inside an Otherwise arm must not hold on every record that takes the arm: the
// empty record takes it here, and Commands().None() holds there.
func TestOtherwiseRequirementsAreCheckedForVacuity(t *testing.T) {
	api := Host("api.example.com")
	vacuous := Case{ID: "v/otherwise", Wordings: []Wording{{ID: "w", Text: "x"}},
		Check: func(t *T, r *Record) {
			t.Switch(
				When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		}}
	f := strings.Join(validateWith(NewSuite(Product{}, Cases(vacuous)), nil).findings, "\n")
	if !strings.Contains(f, "proves nothing") || !strings.Contains(f, "Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under Otherwise:\n%s", f)
	}

	// A requirement under Otherwise that fails on the record taking it is fine.
	fine := vacuous
	fine.ID = "v/otherwise-fine"
	fine.Check = func(t *T, r *Record) {
		t.Switch(
			When(r.Requests().To(api.Path("/a")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
			Otherwise(func(t *T) { t.Require(r.Requests().To(api.Path("/c")).Exists()) }),
		)
	}
	if f := validateWith(NewSuite(Product{}, Cases(fine)), nil).findings; len(f) > 0 {
		t.Fatalf("findings for a sound Otherwise: %q", f)
	}

	// Under a Branch the empty record doesn't take, the record is built from the Branch's condition.
	nested := vacuous
	nested.ID = "v/otherwise-nested"
	nested.Check = func(t *T, r *Record) {
		t.Branch(r.Requests().To(api.Path("/a")).Exists(), func(t *T) {
			t.Switch(
				When(r.Requests().To(api.Path("/x")).Exists(), func(t *T) { t.Require(r.Requests().To(api.Path("/b")).Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exactly(0)) }),
			)
		})
	}
	f = strings.Join(validateWith(NewSuite(Product{}, Cases(nested)), nil).findings, "\n")
	if !strings.Contains(f, "takes Otherwise") {
		t.Fatalf("no finding for the vacuous requirement under a nested Otherwise:\n%s", f)
	}
}
