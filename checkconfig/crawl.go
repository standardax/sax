package checkconfig

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/redact"
)

// Seeds are the pages a crawl starts from: those vendor.json names, the home page first, then the
// docs roots, pages and pricing, then the crawl block's seeds.
func (c *Config) Seeds() []string {
	out := slices.DeleteFunc(append(append(append([]string{c.Home}, c.Docs...), c.Pages...), c.Pricing), func(s string) bool { return s == "" })
	if c.Crawl != nil {
		out = append(out, c.Crawl.Seeds...)
	}
	return out
}

// crawlScope is the crawl's scope from vendor.json, with its warnings.
func (c *Config) crawlScope() (*crawl.Scope, []string, error) {
	var include, exclude []string
	if c.Crawl != nil {
		include, exclude = c.Crawl.IncludeHosts, c.Crawl.Exclude
	}
	return crawl.NewScope(c.Domains, c.Seeds(), include, exclude)
}

// excludeRE is an exclude prefix: a path of plain segments, no glob or regex characters, and no
// percent-escape or ";" (a path is compared decoded and cut at ";", so neither would ever match).
var excludeRE = regexp.MustCompile(`^(/[A-Za-z0-9._~!$&'()+,=:@-]+)+/?$`)

// validateCrawl is Validate's checks of the crawl block, each problem through bad: the caps within
// their ceilings, exclude's prefixes plain paths, and the seeds and include_hosts in scope (on
// domains, not a sign-in, app or user-content host, not an IP address).
func (c *Config) validateCrawl(bad badFunc) {
	cc := c.Crawl
	if cc == nil {
		return
	}
	for _, cp := range []struct {
		name    string
		v, ceil int
	}{{"max_pages", cc.MaxPages, crawl.MaxPagesCeiling}, {"max_mb", cc.MaxMB, crawl.MaxMBCeiling}, {"max_minutes", cc.MaxMinutes, crawl.MaxMinutesCeiling}, {"max_age_days", cc.MaxAgeDays, crawl.MaxAgeDaysCeiling}} {
		if cp.v < 0 || cp.v > cp.ceil {
			bad("crawl."+cp.name, "crawl.%s: %d must be between 1 and %d (0 or absent: the default)", cp.name, cp.v, cp.ceil)
		}
	}
	for i, e := range cc.Exclude {
		if !excludeRE.MatchString(e) || slices.Contains(strings.Split(e, "/"), "..") || slices.Contains(strings.Split(e, "/"), ".") {
			bad(fmt.Sprintf("crawl.exclude[%d]", i), "crawl.exclude[%d]: %q must be a path prefix such as /careers: plain segments, no wildcard, percent-escape or ;", i, mcptool.CleanMax(e, 80))
		}
	}
	sc, _, err := c.crawlScope()
	if err != nil {
		bad("crawl", "crawl: %v", err)
		return
	}
	for i, s := range cc.Seeds {
		if _, ok := sc.URL(s); !ok {
			bad(fmt.Sprintf("crawl.seeds[%d]", i), "crawl.seeds[%d]: %q isn't in the crawl's scope (https on 443, a host on domains, no query, not a sign-in, account or user-content path)", i, mcptool.CleanMax(redact.ShownURL(s), 200))
		}
	}
}
