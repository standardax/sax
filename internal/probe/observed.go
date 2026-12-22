package probe

// What the probe observed, as structured values (probe.json, additively): a later compare of two
// probes says changed or unchanged from these, never from a summary's text. Every field here is
// set from what was read and parsed. A probe.json written before them has none: read as unknown.

// ObservedState is what a check observed (Result.ObservedState), for the checks that record one:
// pricing_text (Pricing) and openapi-findable (OpenAPI). Nil when the check couldn't settle what
// it looked for (not checked, not settled, cut by the deadline), and for every other check.
type ObservedState struct {
	Pricing *PricingState `json:"pricing,omitempty"`
	OpenAPI *OpenAPIState `json:"openapi,omitempty"`
}

// MaxObservedPrices is the most prices PricingState.Prices keeps.
const MaxObservedPrices = 20

// PricingState is what pricing_text read on the pricing page.
type PricingState struct {
	// Page is the pricing page, where it landed.
	Page string `json:"page"`
	// Prices are the prices it shows as text without JavaScript: distinct, in the page's order, at
	// most MaxObservedPrices; empty for none.
	Prices []string `json:"prices"`
	// Count is how many distinct prices it shows, the cut aside.
	Count int `json:"count"`
	// Truncated is whether the page was cut at the probe's read cap (PageMaxBody): Prices and
	// Count are then what the part read shows, and the page may show more.
	Truncated bool `json:"truncated,omitempty"`
}

// How openapi-findable found the spec it read (OpenAPIState.Via).
const (
	ViaConfigured = "configured" // the spec the config names
	ViaLLMSTxt    = "llms_txt"   // a link in an llms.txt
	ViaDocsLink   = "docs_link"  // a link on a docs root
	ViaUsualPath  = "usual_path" // a path agents try (/openapi.json and the like)
)

// OpenAPIState is what openapi-findable found.
type OpenAPIState struct {
	// Found is whether a spec parsed with operations (or the configured one parsed at all): the
	// spec the report keeps (Report.Spec).
	Found bool `json:"found"`
	// URL, Version and Operations describe the spec: the one found, else one that parsed with no
	// operations (webhooks or components only); empty and 0 when none parsed.
	URL        string `json:"url,omitempty"`
	Version    string `json:"version,omitempty"`
	Operations int    `json:"operations"`
	// Via is how URL was found: ViaConfigured, ViaLLMSTxt, ViaDocsLink or ViaUsualPath.
	Via string `json:"via,omitempty"`
	// Tried counts the candidate URLs read; Unanswered those that got no answer (refused by the
	// envelope or the request cap, cut by the deadline, a network error, a 5xx): with any, a spec not
	// found may be one the probe couldn't reach.
	Tried      int `json:"tried"`
	Unanswered int `json:"unanswered"`
}

// LLMSTxt is what the probe read of llms.txt (Report.LLMSTxt). llms.txt isn't a check of its own:
// this records what discovery read, for comparing probes.
type LLMSTxt struct {
	// Found is whether any host answered an llms.txt (a 200 that isn't an HTML page).
	Found bool `json:"found"`
	// URLs are the llms.txt files read, where each landed; Tried every llms.txt URL asked for;
	// Unanswered those of Tried that got no answer (refused by the envelope or the request cap, cut
	// by the deadline, a network error, a 5xx): with any, found false may be one the probe couldn't
	// reach. A tried URL not in Unanswered answered without one (a 404, an HTML page).
	URLs       []string `json:"urls"`
	Tried      []string `json:"tried"`
	Unanswered []string `json:"unanswered"`
	// Links counts the distinct links the files list, on any host, as listed; LinksRead the ones
	// the probe read and got an answer for (at most LinksPerLLMS a file).
	Links     int `json:"links"`
	LinksRead int `json:"links_read"`
	// DeadLinks are the links read that answered 404 or 410, as read (http upgraded to https, as
	// an agent's fetch tool reads it).
	DeadLinks []string `json:"dead_links"`
	// StaleLinks are the links read, on the vendor's hosts, that stale-pages found naming a
	// deprecated phrase, as read (DeadLinks' form); StaleChecked is whether stale-pages read them
	// (it runs only with the config's deprecated phrases).
	StaleLinks   []string `json:"stale_links"`
	StaleChecked bool     `json:"stale_checked"`
}

// Targeted is what a probe was pointed at (Report.Target): what two probes must share to compare.
type Targeted struct {
	Main    string   `json:"main,omitempty"`
	Domains []string `json:"domains,omitempty"`
	Docs    []string `json:"docs,omitempty"`
	Pages   []string `json:"pages,omitempty"`
	Pricing string   `json:"pricing,omitempty"`
	API     string   `json:"api,omitempty"`
	// APIFrom is where API came from when it wasn't given (Target.APIFrom): APIFromSpec.
	APIFrom   string   `json:"api_from,omitempty"`
	APIProbe  string   `json:"api_probe,omitempty"`
	OpenAPI   string   `json:"openapi,omitempty"`
	MCP       string   `json:"mcp,omitempty"`
	Standards []string `json:"standards,omitempty"`
	// FindChooseOnly marks a peer's probe: the Find and Choose stages' checks only.
	FindChooseOnly bool `json:"find_choose_only,omitempty"`
}

// targeted is t as Report.Target records it.
func targeted(t Target) *Targeted {
	return &Targeted{Main: t.Main, Domains: t.Domains, Docs: t.Docs, Pages: t.Pages, Pricing: t.Pricing, API: t.API, APIFrom: t.APIFrom,
		APIProbe: t.APIProbe, OpenAPI: t.OpenAPI, MCP: t.MCP, Standards: t.Standards, FindChooseOnly: t.FindChooseOnly}
}

// unanswered reports whether a request settled nothing about its page: no answer (refused, cut,
// a network error), a server error (5xx), a rate limit (429) or a request timeout (408). A 404 or
// an HTML page is an answer: the file isn't there.
func unanswered(r *Response) bool {
	return r == nil || !r.OK() || r.Status >= 500 || r.Status == 429 || r.Status == 408
}

// gone reports whether a response says its page isn't there (404 or 410).
func gone(r *Response) bool {
	return r != nil && r.OK() && (r.Status == 404 || r.Status == 410)
}
