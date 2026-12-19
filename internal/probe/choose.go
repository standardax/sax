package probe

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

var priceRE = regexp.MustCompile(`(?:[$€£]\s?\d[\d,]*(?:\.\d+)?|\b\d[\d,]*(?:\.\d+)?\s?(?:USD|EUR|GBP)\b)`)

// legalAmountRE is legal text naming a company's capital (a footer's registration line), read just
// before an amount: that amount isn't a price.
var legalAmountRE = regexp.MustCompile(`(?i)\b(share capital|capital social|capitale sociale|cap\.?\s*soc\b|stammkapital|grundkapital|registered capital|capital stock)`)

// legalLookback is how many characters before an amount legalAmountRE reads.
const legalLookback = 48

// pricesIn is the amounts in text that read as prices: each priceRE match, spaces and a trailing
// comma removed, unless the legalLookback characters before it, after the amount before it, name a
// company's capital (so a price after the capital's amount stays).
func pricesIn(text string) []string {
	var found []string
	prev := 0 // where the amount before ends
	for _, m := range priceRE.FindAllStringIndex(text, -1) {
		// Only the bytes the lookback can reach are decoded: a long page has many amounts.
		before := []rune(strings.ToValidUTF8(text[max(prev, m[0]-4*legalLookback):m[0]], ""))
		prev = m[1]
		if legalAmountRE.MatchString(string(before[max(0, len(before)-legalLookback):])) {
			continue
		}
		// A list's comma after an amount isn't part of it.
		found = append(found, strings.TrimRight(strings.ReplaceAll(text[m[0]:m[1]], " ", ""), ","))
	}
	return found
}

// pricingText: prices are text on the pricing page (a Fact).
func (r *run) pricingText() {
	res := Result{ID: checkcatalog.PricingText, Stage: "Choose", Status: Fact}
	raw := r.t.Pricing
	if raw == "" && r.main != nil {
		raw = r.main.Scheme + "://" + r.main.Host + "/pricing"
	}
	if raw == "" {
		res.Status, res.Summary = NotChecked, "no pricing page"
		r.add(res)
		return
	}
	resp := r.c.Do(r.ctx, Request{URL: raw, Check: checkcatalog.PricingText, MaxBody: PageMaxBody})
	r.pricing = resp
	res.Evidence = appendN(res.Evidence, resp.N)
	if !resp.OK() || resp.Status != 200 {
		res.Status, res.Summary = NotChecked, fmt.Sprintf("%s answered %s", raw, statusText(resp.Status, resp.Error+resp.Refused))
		r.add(res)
		return
	}
	text := string(resp.Body)
	if looksHTML(resp.Body, resp.Header["content-type"]) {
		text = visibleText(text)
	}
	prices := uniq(pricesIn(text)...)
	final := withoutBareQuery(resp.FinalURL)
	st := &PricingState{Page: final, Prices: append([]string{}, prices[:min(len(prices), MaxObservedPrices)]...), Count: len(prices),
		Truncated: resp.Truncated}
	res.ObservedState = &ObservedState{Pricing: st} // add drops it when not settled
	switch {
	case len(prices) == 0 && resp.Truncated:
		// The prices may be past the cut: a page read in part settles nothing.
		res.Status = NotSettled
		res.Summary = fmt.Sprintf("%s was cut off at the probe's %s read cap before any price appeared; can't tell whether it shows prices as text", final, capText(len(resp.Body)))
	case len(prices) == 0:
		res.Summary = fmt.Sprintf("%s shows no price as text without JavaScript", final)
	default:
		if len(prices) > 6 {
			prices = prices[:6]
		}
		res.Summary = fmt.Sprintf("%s shows prices as text: %s", final, strings.Join(prices, ", "))
	}
	r.add(res)
}

// withoutBareQuery is u without a "?" that ends it with nothing after (a redirect to /pricing/?
// is the same page); a "?" inside a query's value stays.
func withoutBareQuery(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 && i == len(u)-1 {
		return u[:i]
	}
	return u
}

var staleSkipRE = regexp.MustCompile(`(?i)(changelog|release-notes|releases|migrat|deprecat|upgrade|legacy|sunset|/blog/|whats-new|what-s-new)`)

// stalePages: the vendor's own pages that still name what it deprecated (a Fact).
func (r *run) stalePages() {
	if len(r.t.Stale) == 0 {
		return
	}
	res := Result{ID: checkcatalog.StalePages, Stage: "Choose", Status: Fact}
	group := append(append([]*Response(nil), r.pages...), r.llms...)
	if r.pricing != nil {
		group = append(group, r.pricing)
	}
	var hits, staleLinks []string
	read := 0
	for _, p := range group {
		if !p.OK() || p.Status != 200 || staleSkipRE.MatchString(p.FinalURL) {
			continue
		}
		read++
		text := string(p.Body)
		if looksHTML(p.Body, p.Header["content-type"]) {
			text = visibleText(text)
		}
		for _, ph := range r.t.Stale {
			if ph.Text != "" && strings.Contains(text, ph.Text) {
				hits = append(hits, fmt.Sprintf("%s names %q", p.FinalURL, ph.Text))
				res.Evidence = appendN(res.Evidence, p.N)
				if r.llmsLinks[p.URL] {
					staleLinks = append(staleLinks, cmp.Or(p.FinalURL, p.URL))
				}
			}
		}
	}
	switch {
	case read == 0:
		res.Status, res.Summary = NotChecked, "no docs page read (changelogs and migration guides aside)"
	case len(hits) > 0:
		res.Summary = fmt.Sprintf("of %d pages read, these still name what's deprecated: %s", read, strings.Join(hits, "; "))
	default:
		res.Summary = fmt.Sprintf("none of the %d pages read names a deprecated phrase", read)
	}
	r.add(res)
	// What it flagged among llms.txt's links, once it settled (read pages, not cut by the deadline).
	if ll := r.rep.LLMSTxt; ll != nil && r.rep.Results[len(r.rep.Results)-1].Status == Fact {
		ll.StaleChecked, ll.StaleLinks = true, append(ll.StaleLinks, uniq(staleLinks...)...)
	}
}
