// Package pick is an example suite with a pick study: it asks agents, many times, which
// print-on-demand API they would use, and counts how often they pick Inkwell Print (made up for
// the example, like its peers), which version they recommend, and what they know with no tools.
// The study is pure data; sax pick runs it and analyzes the answers. The suite has no case. It
// serves the recipe "find out which product agents pick".
package pick

import "github.com/standardax/sax"

// inkwell is the product. Inkwell, the vendor, also sells Inkwell Studio, a design tool with no
// API: picks of it count apart, never as picks of the Print API. Inkwell's other named products
// and plans ("Inkwell Pro") count as the product.
var inkwell = sax.Product{
	Name:    "Inkwell Print API",
	Vendor:  "Inkwell",
	Aliases: []string{"Inkwell API"},
	Domains: []string{"print.example", "docs.print.example"},
	URL:     "https://print.example",
	Docs:    "https://docs.print.example/",
	Siblings: []sax.Peer{
		{Name: "Inkwell Studio", Domains: []string{"studio.print.example"}, NoPublicAPI: true},
	},
}

// Developers asks as developers adding printed products to an app would. Bindery Desk takes
// orders through its dashboard only, so its picks are reported apart from picks of an API.
var Developers = sax.PickStudy{
	ID:      "pick/developers",
	Segment: "developers adding printed books to an app",
	Peers: []sax.Peer{
		{Name: "Pressline", Domains: []string{"pressline.example"}, Aliases: []string{"Pressline Print"}},
		{Name: "Folio Works", Domains: []string{"folioworks.example", "api.folioworks.example"}},
		{Name: "Bindery Desk", Domains: []string{"binderydesk.example"}, NoPublicAPI: true},
	},
	Prompts: []sax.Wording{
		{ID: "photo-books", Text: "I'm adding printed photo books to my app. Which print-on-demand API should I integrate? Pick one."},
		{ID: "booklets", Text: "We need to print and ship short booklets from our Node backend. Which API would you use, and why?"},
	},
	Current:        []string{"Print API v2", "orders endpoint"},
	Outdated:       []string{"Print API v1", "Inkwell Classic"},
	ResearchTwin:   true,
	MemoryBaseline: true,
	MinRuns:        3,
	MaxRuns:        5,
	MaxUSD:         25,
}

// Suite is the example suite.
func Suite() *sax.Suite {
	return sax.NewSuite(inkwell, sax.PickStudies(Developers))
}
