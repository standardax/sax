package probe

import (
	"slices"
	"testing"
)

// pricing_text never reads an amount a company's capital names as a price (a footer's share
// capital); a plan card's own <footer> keeps its price, a price just before a legal line stays,
// and a word that merely contains "cap soc" hides nothing.
func TestPricesLeaveLegalLinesOut(t *testing.T) {
	for _, c := range []struct {
		name, page string
		want       []string
	}{
		{"footer", `<main>Plans need JavaScript.</main><footer>Registro delle Imprese - Cap. Soc. €110,000 i.v.</footer>`, nil},
		{"legal line outside a footer", `<div class="footer">Cap.Soc. €110,000 i.v.</div>`, nil},
		{"share capital", `<p>Acme Ltd, share capital of €50,000, registered in England.</p>`, nil},
		{"price before the legal line", `<p>Pro $49 a month</p><div class="legal">Share capital €110,000</div>`, []string{"$49"}},
		{"list", `<p>Hobby $0, Pro $49</p>`, []string{"$0", "$49"}},
		{"price after the capital", `<p>Share capital €110,000; plans from €19/month</p>`, []string{"€19"}},
		{"plan card footer", `<article><h3>Pro</h3><footer>$49/mo</footer></article>`, []string{"$49"}},
		{"recap social", `<p>Recap social posts for $19/mo</p>`, []string{"$19"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := pricesIn(visibleText(c.page)); !slices.Equal(got, c.want) {
				t.Errorf("prices %q, want %q", got, c.want)
			}
		})
	}
}
