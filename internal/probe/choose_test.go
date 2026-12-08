package probe

import (
	"slices"
	"testing"
)

// pricing_text reads prices from the page's visible text without its footer, and never an amount
// a company's capital names (a share capital in a legal line outside a <footer> too); a "<footer>"
// in a comment or a script's string hides nothing, and a price just before a legal line stays.
func TestPricesLeaveLegalLinesOut(t *testing.T) {
	for _, c := range []struct {
		name, page string
		want       []string
	}{
		{"footer", `<main>Plans need JavaScript.</main><footer>Registro delle Imprese - Cap. Soc. €110,000 i.v.</footer>`, nil},
		{"legal line outside a footer", `<div class="footer">Cap.Soc. €110,000 i.v.</div>`, nil},
		{"share capital", `<p>Acme Ltd, share capital of €50,000, registered in England.</p>`, nil},
		{"price before the legal line", `<p>Pro $49 a month</p><div class="legal">Share capital €110,000</div>`, []string{"$49"}},
		{"footer in a comment and a script", `<!-- <footer> --><script>const f = "<footer>";</script><p>Hobby $0, Pro $49</p>`, []string{"$0", "$49"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := pricesIn(visibleTextWithout(c.page, footerTags...)); !slices.Equal(got, c.want) {
				t.Errorf("prices %q, want %q", got, c.want)
			}
		})
	}
}
