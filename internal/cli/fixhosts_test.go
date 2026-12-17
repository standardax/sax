package cli

import (
	"slices"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

// fix's cassette serves the product's domains, its docs root's host and the candidate's hosts, the
// same in every arm; nothing else.
func TestCassetteHosts(t *testing.T) {
	s := &suite.Suite{Product: measure.Product{Domains: []string{"acme.example", "https://www.shared.example/acme/", "Acme.example"}},
		Docs: "https://acme.readme.example/docs"}
	got := cassetteHosts(s, []runner.Page{{Prefix: "https://docs.acme.example/guide/"}}, []runner.PageURL{{Origin: "https://preview-origin.example/"}})
	want := []string{"acme.example", "www.shared.example/acme", "acme.readme.example", "docs.acme.example", "preview-origin.example"}
	if !slices.Equal(got, want) {
		t.Errorf("hosts %q, want %q", got, want)
	}
	if got := cassetteHosts(&suite.Suite{}, nil, nil); len(got) != 0 {
		t.Errorf("no product: %q", got)
	}
}
