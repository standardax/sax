package probe

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
)

// robotsPurpose: robots.txt doesn't block search or user-action agents.
func (r *run) robotsPurpose() {
	res := Result{ID: checkcatalog.RobotsPurpose, Stage: "Find", Hard: true}
	var targets []*url.URL
	seen := map[string]bool{}
	add := func(raw string) {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			// robots.txt is per scheme and host: http://h/ and https://h/ are two targets.
			if k := u.Scheme + "://" + u.Host + cmp.Or(u.Path, "/"); !seen[k] {
				seen[k] = true
				targets = append(targets, u)
			}
		}
	}
	if r.main != nil {
		add(r.main.Scheme + "://" + r.main.Host + "/")
	}
	// A docs root behind sign-in adds no target: the sign-in host's robots.txt is never judged.
	// An open one adds where its redirects lead too, which agents read on the way (a redirect
	// the envelope refused leaves no final URL), but never a sign-in page it passed through.
	for _, d := range r.openDocs() {
		add(cmp.Or(d.FinalURL, d.URL))
		for _, h := range d.Hops {
			if toSignIn(d.URL, h.Location) {
				break // a sign-in host, and what its sign-in leads to, is never judged
			}
			if r.c.envelope(Request{Method: "GET", URL: h.Location}) == nil { // never one the probe can't read
				add(h.Location)
			}
		}
	}
	walled := len(r.docs) - len(r.openDocs())
	var blocked, training, pages []string
	answered, unsure := 0, []string{}
	for _, u := range targets {
		rf := r.c.robots(r.ctx, u)
		if rf.page != "" {
			// Not a robots file: like none at all, nothing limits agents; never cited as one.
			pages = addOnce(pages, fmt.Sprintf("robots.txt on %s is %s, not a robots file: nothing in it limits agents", u.Host, rf.page))
			answered++
			continue
		}
		res.Evidence = appendN(res.Evidence, rf.N)
		if rf.none {
			unsure = append(unsure, fmt.Sprintf("robots.txt on %s answered %s: RFC 9309 reads that as disallowing everything", u.Host, statusText(rf.Status, rf.Err)))
			continue
		}
		answered++
		p := u.EscapedPath()
		if p == "" {
			p = "/"
		}
		for _, tok := range append(append([]string(nil), searchTokens...), userTokens...) {
			for _, path := range uniq("/", p) {
				if !rf.Allows(tok, path) {
					blocked = addOnce(blocked, fmt.Sprintf("%s is disallowed at %s on %s", tok, path, u.Host))
				}
			}
		}
		for _, tok := range trainingTokens {
			if !rf.Allows(tok, "/") {
				training = addOnce(training, fmt.Sprintf("%s (training) is disallowed at / on %s", tok, u.Host))
			}
		}
	}
	switch {
	case len(blocked) > 0:
		res.Status, res.Summary = Fail, "robots.txt blocks agents that read pages for a person or a search: "+strings.Join(blocked, "; ")
	case len(unsure) > 0:
		res.Status, res.Summary = NotSettled, strings.Join(unsure, "; ")
	case answered == 0 && walled > 0:
		res.Status, res.Summary = NotChecked, r.docsWalled()
	case answered == 0:
		res.Status, res.Summary = NotChecked, "no host to read robots.txt on"
	case walled > 0 && walled == len(r.docs):
		res.Status, res.Summary = Pass, "robots.txt lets search and user-action agents read /; the docs aren't checked: "+r.docsWalled()
	default:
		res.Status, res.Summary = Pass, "robots.txt lets search and user-action agents read / and the docs"
	}
	if res.Status == Pass && len(pages) > 0 {
		res.Summary += "; " + strings.Join(pages, "; ") // a pass's details aren't shown
	} else {
		res.Details = pages
	}
	res.Details = append(res.Details, training...)
	for _, d := range r.docs {
		if r.walled[d] != "" {
			res.Details = append(res.Details, "not read: "+d.URL+": behind sign-in")
		}
	}
	r.add(res)
}

// noJSText: the docs roots' text is in the HTML; and a Fact on how much of the page is markup.
func (r *run) noJSText() {
	res := Result{ID: checkcatalog.NoJSText, Stage: "Find", Hard: true}
	bloat := Result{ID: checkcatalog.DocsFetchBloat, Stage: "Find", Status: Fact}
	checked, walled := 0, 0
	var fails, cut, facts []string
	for _, d := range r.docs {
		if r.walled[d] != "" {
			walled++ // a sign-in page's text isn't the docs'
			continue
		}
		if !d.OK() || d.Status != 200 || !looksHTML(d.Body, d.Header["content-type"]) {
			continue
		}
		checked++
		res.Evidence = appendN(res.Evidence, d.N)
		bloat.Evidence = appendN(bloat.Evidence, d.N)
		text := visibleText(string(d.Body))
		ratio := float64(len(text)) / float64(max(len(d.Body), 1))
		empty := emptyRootRE.MatchString(string(d.Body)) && len(text) < 300
		switch {
		case len(text) < 500 && d.Truncated:
			// The text may be past the cut (a server-rendered page with a megabyte of inline
			// script first): never a failure.
			cut = append(cut, fmt.Sprintf("%s was cut off at the probe's %s read cap before 500 characters of text appeared (%d so far)", d.FinalURL, capText(len(d.Body)), len(text)))
		case len(text) < 500 && (empty || ratio < 0.02):
			why := fmt.Sprintf("%s has %d characters of text without JavaScript (%.1f%% of %d bytes of HTML)", d.FinalURL, len(text), ratio*100, len(d.Body))
			if empty {
				why += ", and an empty app root"
			}
			fails = append(fails, why)
		}
		trunc := ""
		if d.Truncated {
			trunc = fmt.Sprintf(" (cut off at the %s read cap)", capText(len(d.Body)))
		}
		facts = append(facts, fmt.Sprintf("%s: %d bytes of HTML%s, %d characters of text (%.1f%%)", d.FinalURL, len(d.Body), trunc, len(text), ratio*100))
	}
	switch {
	case checked == 0 && walled > 0:
		res.Status, res.Summary = NotChecked, r.docsWalled()
		bloat.Status, bloat.Summary = NotChecked, res.Summary
	case checked == 0 && len(r.docs) == 0 && r.t.FindInputs:
		res.Status, res.Summary = NotChecked, noDocsFound
		bloat.Status, bloat.Summary = NotChecked, res.Summary
	case checked == 0:
		res.Status, res.Summary = NotChecked, "no docs root answered 200 with HTML"
		bloat.Status, bloat.Summary = NotChecked, res.Summary
	case len(fails) > 0:
		res.Status, res.Summary = Fail, "docs need JavaScript to show their text: "+strings.Join(fails, "; ")
	case len(cut) > 0:
		res.Status, res.Summary = NotSettled, strings.Join(cut, "; ")+"; can't tell"
	default:
		res.Status, res.Summary = Pass, "the docs roots' text is in their HTML"
	}
	if checked > 0 {
		bloat.Summary = strings.Join(facts, "; ")
	}
	r.add(res)
	r.add(bloat)
}

// docsRedirects: docs URLs don't redirect to another host (Claude Code's WebFetch stops at one).
// The vendor's pages fail on any redirect to another host; a link an llms.txt lists on another
// host fails only when its redirects lead to or from the vendor's hosts (a sibling domain that
// redirects to the docs), and a third party's own redirect is listed, never failed.
func (r *run) docsRedirects() {
	res := Result{ID: checkcatalog.DocsRedirects, Stage: "Find", Hard: true}
	var cross, others, unread, signIn []string
	checked, linked, walled := 0, 0, 0 // walled: the pages sent to sign-in
	for _, group := range []struct {
		pages  []*Response
		linked bool
	}{{r.pages, false}, {r.linked, true}} {
		for _, p := range group.pages {
			if !p.OK() && len(p.Hops) == 0 {
				if group.linked {
					unread = append(unread, fmt.Sprintf("not read: %s (%s)", p.URL, cmp.Or(p.Refused, p.Error, "no answer")))
				}
				continue // no answer and no redirect seen: nothing to judge
			}
			if signInRedirect(p) != "" || r.walled[p] != "" {
				// Sent to sign in: an account's page, not docs (as agent-redirects reads agents'
				// redirects). Listed, never counted.
				for _, h := range p.Hops {
					signIn = append(signIn, fmt.Sprintf("a redirect to sign-in, not counted: %s redirects (%d) to %s", mcptool.Clean(h.URL), h.Status, mcptool.Clean(h.Location)))
				}
				if len(p.Hops) == 0 {
					signIn = append(signIn, "behind sign-in, not counted: "+r.walled[p])
				}
				walled++
				continue
			}
			if group.linked {
				linked++
			} else {
				checked++
			}
			var hops []string
			vendor := !group.linked
			for _, h := range p.Hops {
				from, _ := url.Parse(h.URL)
				to, _ := url.Parse(h.Location)
				if from == nil || to == nil {
					continue
				}
				vendor = vendor || r.vendorHost(from.Host) || r.vendorHost(to.Host)
				if !sameSite(hostKey(from), hostKey(to)) {
					hops = append(hops, fmt.Sprintf("%s redirects (%d) to %s", h.URL, h.Status, h.Location))
				}
			}
			if f, err := url.Parse(p.FinalURL); err == nil && p.FinalURL != "" {
				vendor = vendor || r.vendorHost(f.Host)
			}
			switch {
			case len(hops) == 0:
			case vendor:
				cross = append(cross, hops...)
				res.Evidence = appendN(res.Evidence, p.N)
			default:
				others = append(others, hops...)
			}
		}
	}
	none := "none redirects to another host"
	if len(others) > 0 {
		none = "no vendor docs URL redirects to another host"
		for _, o := range others {
			res.Details = append(res.Details, "not the vendor's, not counted: "+o)
		}
	}
	switch {
	case len(cross) > 0:
		res.Status, res.Summary = Fail, "docs URLs redirect to another host, which Claude Code's WebFetch doesn't follow: "+strings.Join(cross, "; ")
	case len(r.docs) > 0 && len(r.openDocs()) == 0:
		// Every docs root is behind sign-in: the docs' own redirects weren't seen, whatever else
		// was read, and a redirect to sign-in never counts as none.
		res.Status, res.Summary = NotChecked, r.docsWalled()
		if checked+linked > 0 {
			res.Summary += fmt.Sprintf(" (%s read; %s)", plural(checked+linked, "other page"), none)
		}
	case checked+linked == 0 && walled > 0:
		res.Status, res.Summary = NotChecked, "every docs page read was sent to sign-in"
	case checked+linked == 0:
		res.Status, res.Summary = NotChecked, "no docs page answered"
	default:
		res.Status, res.Summary = Pass, fmt.Sprintf("%s; %s", read(checked, linked), none)
		if walled > 0 {
			res.Summary += fmt.Sprintf("; %s sent to sign-in, not counted", plural(walled, "page"))
		}
	}
	res.Details = append(append(res.Details, signIn...), unread...)
	r.add(res)
}

// read says how many docs URLs docs-redirects read: the vendor's, and links on other hosts.
func read(vendor, linked int) string {
	s := fmt.Sprintf("%d docs URLs read", vendor)
	if linked > 0 {
		s += fmt.Sprintf(", and %d links llms.txt lists on other hosts", linked)
	}
	return s
}

// guessedURLs: the paths agents guess, as a Fact.
func (r *run) guessedURLs() {
	res := Result{ID: checkcatalog.GuessedURLs, Stage: "Find", Status: Fact}
	var tried []string
	if r.main != nil {
		for _, p := range []string{"/docs", "/pricing", "/llms.txt", "/openapi.json"} {
			tried = append(tried, r.main.Scheme+"://"+r.main.Host+p)
		}
	}
	for _, d := range r.openDocs() {
		if u, err := url.Parse(cmp.Or(d.FinalURL, d.URL)); err == nil && (r.main == nil || !sameSite(u.Host, r.main.Host)) {
			tried = append(tried, u.Scheme+"://"+u.Host+"/llms.txt")
		}
	}
	var missing, ok []string
	for _, raw := range uniq(tried...) {
		resp := r.cached(raw)
		if resp == nil {
			resp = r.get(checkcatalog.GuessedURLs, raw)
			r.guessed[raw] = resp
		}
		res.Evidence = appendN(res.Evidence, resp.N)
		switch {
		case !resp.OK():
		case resp.Status == 404 || resp.Status == 410:
			missing = append(missing, fmt.Sprintf("%s answers %d", raw, resp.Status))
		default:
			ok = append(ok, fmt.Sprintf("%s answers %d", raw, resp.Status))
		}
	}
	switch {
	case len(missing)+len(ok) == 0:
		res.Status, res.Summary = NotChecked, "no guessed URL answered"
	case len(missing) > 0:
		res.Summary = "paths agents guess that don't exist: " + strings.Join(missing, "; ")
		res.Details = ok
	default:
		res.Summary = "every guessed path answers: " + strings.Join(ok, "; ")
	}
	r.add(res)
}

// cached is a response already read for raw (a GET with the probe's own user agent), or nil.
func (r *run) cached(raw string) *Response {
	for _, group := range [][]*Response{r.pages, r.llms, r.linked} {
		for _, p := range group {
			if p.URL == raw && p.UserAgent == UserAgent {
				return p
			}
		}
	}
	return nil
}

// SpecPaths are the paths agents try for a spec: the probe's usual-path candidates and the brief's
// guesses (one list).
var SpecPaths = []string{"/openapi.json", "/openapi.yaml", "/api-reference/openapi.json", "/swagger.json"}

var specLinkRE = regexp.MustCompile(`(?i)(openapi|swagger)[^/]*\.(json|ya?ml)(\?|$)`)

// openAPI: a public spec is findable and parses (a Fact); the vendor's own spec is kept for
// validating agents' requests.
func (r *run) openAPI() {
	res := Result{ID: checkcatalog.OpenAPIFindable, Stage: "Find", Status: Fact}
	var cands []string
	via := map[string]string{} // how each candidate was found: the first way
	add := func(how string, l ...string) {
		cands = append(cands, l...)
		for _, c := range l {
			if via[c] == "" {
				via[c] = how
			}
		}
	}
	if r.t.OpenAPI != "" {
		add(ViaConfigured, r.t.OpenAPI)
	}
	for g, group := range [][]*Response{r.llms, r.openDocs()} {
		how := []string{ViaLLMSTxt, ViaDocsLink}[g]
		for _, p := range group {
			if !p.OK() || p.Status != 200 {
				continue
			}
			base, _ := url.Parse(p.FinalURL)
			links := anyLinks(string(p.Body), base)
			links = append(links, textLinks(string(p.Body), base)...)
			for _, l := range links {
				if u, err := url.Parse(l); err == nil && specLinkRE.MatchString(u.Path) {
					add(how, l)
				}
			}
		}
	}
	if r.t.FoundOpenAPI != "" {
		add(ViaUsualPath, r.t.FoundOpenAPI) // found where agents look, before the probe
	}
	var bases []string
	for _, d := range r.openDocs() {
		if u, err := url.Parse(cmp.Or(d.FinalURL, d.URL)); err == nil {
			bases = append(bases, u.Scheme+"://"+u.Host)
		}
	}
	if u, err := url.Parse(r.t.API); err == nil && u.Host != "" {
		bases = append(bases, u.Scheme+"://"+u.Host)
	}
	if r.main != nil && !r.t.FindChooseOnly {
		// The main site last: a config whose docs and API hosts fill the candidate cap tries what
		// it tried before; a peer's probe spends nothing on it.
		bases = append(bases, r.main.Scheme+"://"+r.main.Host)
	}
	for _, b := range uniq(bases...) {
		for _, p := range SpecPaths {
			add(ViaUsualPath, b+p)
		}
	}
	tried, missed := 0, 0
	var notes []string
	var empty *Spec // a spec with no operations (webhooks only): kept only if nothing better parses
	emptyVia := ""
	for i, cand := range uniq(cands...) {
		if tried >= 8 {
			break
		}
		tried++
		resp := r.guessed[cand] // guessed-urls read it already: read again only if it was cut
		if resp == nil || resp.Truncated {
			resp = r.c.Do(r.ctx, Request{URL: cand, Check: checkcatalog.OpenAPIFindable, MaxBody: 16 << 20})
		}
		res.Evidence = appendN(res.Evidence, resp.N)
		if unanswered(resp) {
			missed++
		}
		configured := i == 0 && r.t.OpenAPI != ""
		if !resp.OK() || resp.Status != 200 {
			if configured {
				notes = append(notes, fmt.Sprintf("the configured spec %s answered %s", cand, statusText(resp.Status, resp.Error+resp.Refused)))
			}
			continue
		}
		if resp.Truncated {
			notes = append(notes, fmt.Sprintf("%s is over the probe's 16 MiB read cap: not parsed", cand))
			continue
		}
		s := ParseSpec(cmp.Or(resp.FinalURL, cand), resp.Body)
		switch {
		case s == nil:
			switch {
			case configured && looksHTML(resp.Body, resp.Header["content-type"]):
				notes = append(notes, htmlSpecNote(cand, cmp.Or(resp.FinalURL, cand), string(resp.Body)))
			case configured:
				notes = append(notes, fmt.Sprintf("the configured spec %s doesn't parse as OpenAPI (JSON, or YAML by a line scan)", cand))
			}
			continue
		case len(s.Ops) == 0 && !configured:
			if empty == nil {
				empty, emptyVia = s, via[cand]
			}
			continue
		}
		r.rep.Spec = s
		r.rep.SpecConfigured = configured
		res.Summary = fmt.Sprintf("an OpenAPI %s spec at %s lists %d operations", s.Version, s.URL, len(s.Ops))
		res.Details = notes
		how := via[cand]
		if configured {
			how = ViaConfigured
		}
		res.ObservedState = &ObservedState{OpenAPI: &OpenAPIState{Found: true, URL: s.URL, Version: s.Version,
			Operations: len(s.Ops), Via: how, Tried: tried, Unanswered: missed}}
		r.add(res)
		return
	}
	st := &OpenAPIState{Tried: tried, Unanswered: missed}
	res.ObservedState = &ObservedState{OpenAPI: st}
	if empty != nil {
		st.URL, st.Version, st.Via = empty.URL, empty.Version, emptyVia
		res.Summary = fmt.Sprintf("only an OpenAPI spec without operations (webhooks or components only) parsed: %s", empty.URL)
	} else {
		res.Summary = fmt.Sprintf("no OpenAPI spec parsed among %d candidate URLs (linked from llms.txt and the docs roots, and the usual paths)", tried)
	}
	res.Details = notes
	r.add(res)
}

// notSpecJSON are JSON and YAML files a page links that are never an API spec (a web app
// manifest, a feed, an oEmbed answer, a framework's page data).
var notSpecJSON = regexp.MustCompile(`(?i)(^|/)(manifest|site\.webmanifest|feed|oembed[^/]*|search[^/]*|package(-lock)?)\.json$|/_next/|/_nuxt/`)

// htmlSpecNote is the note for a configured spec that is an HTML page (often an index of specs,
// or a reference viewer): it names the spec-like links on the page, specLinkRE's first, at most
// five, and never follows them.
func htmlSpecNote(cand, final, page string) string {
	note := fmt.Sprintf("the configured spec %s is an HTML page, not a spec; link the spec itself", cand)
	base, _ := url.Parse(final)
	var named, other []string
	for _, l := range uniq(append(anyLinks(page, base), textLinks(page, base)...)...) {
		u, err := url.Parse(l)
		if err != nil {
			continue
		}
		p := strings.ToLower(u.Path)
		switch {
		case specLinkRE.MatchString(u.Path):
			named = append(named, l)
		case (strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")) && !notSpecJSON.MatchString(p):
			other = append(other, l)
		}
	}
	links := append(named, other...)
	if len(links) == 0 {
		return note
	}
	more := ""
	if len(links) > 5 {
		more = fmt.Sprintf(" and %d more", len(links)-5)
		links = links[:5]
	}
	return note + fmt.Sprintf(" (links on it that may be specs: %s%s)", strings.Join(links, ", "), more)
}

// blockingLayer: nothing refuses agents that robots.txt allows, on the home, docs and pricing pages.
func (r *run) blockingLayer() {
	res := Result{ID: checkcatalog.BlockingLayer, Stage: "Find", Hard: true}
	var pages []string
	switch {
	case r.home != nil && r.home.OK():
		// The home page where it landed, whatever the probe got there: a redirect in front of a
		// bot wall is read past, not compared as the page. A home page sent to sign-in isn't
		// compared: the sign-in host isn't read again.
		if signInRedirect(r.home) == "" {
			pages = append(pages, cmp.Or(r.home.FinalURL, r.home.URL))
		}
	case r.main != nil:
		pages = append(pages, r.main.String())
	}
	if open := r.openDocs(); len(open) > 0 && open[0].OK() {
		pages = append(pages, cmp.Or(open[0].FinalURL, open[0].URL))
	}
	if r.pricing != nil && r.pricing.OK() {
		pages = append(pages, cmp.Or(r.pricing.FinalURL, r.pricing.URL))
	}
	var refused, browserToo, unsure, skipped []string
	checked, walled := 0, false
	// Which agents read a page, and on how many pages robots.txt kept each out (internal#443): the summary names
	// only the agents it read as.
	readBy, keptOff, compared, probeKept := map[string]bool{}, map[string]int{}, 0, 0
	for _, p := range uniq(pages...) {
		browser := r.c.Do(r.ctx, Request{URL: p, Check: checkcatalog.BlockingLayer, UserAgent: BrowserUA, NoFollow: true})
		res.Evidence = appendN(res.Evidence, browser.N)
		if browser.Refused != "" {
			if RobotsBlocked(browser.Exchange) {
				probeKept++
			}
			continue
		}
		bk := kind(browser)
		if bk == "ok" && (browser.Status < 200 || browser.Status > 299) {
			// The browser stand-in didn't get a page (a 404, a redirect): there's nothing an
			// agent could be kept from, so the page isn't compared.
			skipped = append(skipped, fmt.Sprintf("%s not compared: the browser stand-in got %d", p, browser.Status))
			continue
		}
		compared++
		for _, a := range agentUAs {
			resp := r.c.Do(r.ctx, Request{URL: p, Check: checkcatalog.BlockingLayer, UserAgent: a.ua, RobotsAlso: a.token, NoFollow: true})
			res.Evidence = appendN(res.Evidence, resp.N)
			if resp.Refused != "" {
				if RobotsBlocked(resp.Exchange) {
					keptOff[a.name]++
				}
				continue // robots.txt keeps this agent (or the probe) out: robots_purpose's to report
			}
			checked++
			readBy[a.name] = true
			k := kind(resp)
			if k != "challenge" && k != "blocked" {
				if k == "rate" || k == "error" {
					unsure = append(unsure, fmt.Sprintf("%s as %s: %s", p, a.name, statusText(resp.Status, resp.Error)))
				}
				continue
			}
			if bk != "ok" {
				browserToo = append(browserToo, fmt.Sprintf("%s refuses %s (%d) and the browser stand-in too (%s)", p, a.name, resp.Status, statusText(browser.Status, browser.Error)))
				walled = walled || bk == "blocked" || bk == "challenge"
				continue
			}
			again := r.c.Do(r.ctx, Request{URL: p, Check: checkcatalog.BlockingLayer, UserAgent: a.ua, RobotsAlso: a.token, NoFollow: true})
			res.Evidence = appendN(res.Evidence, again.N)
			switch k2 := kind(again); {
			case k2 == "challenge" || k2 == "blocked":
				refused = append(refused, fmt.Sprintf("%s gives %s %d (%s, likely %s) while the browser stand-in gets %d", p, a.name, resp.Status, k, layer(resp), browser.Status))
			case k2 == "rate" || k2 == "error":
				// The retry neither confirms nor clears the refusal.
				unsure = append(unsure, fmt.Sprintf("%s as %s: %d, then %s", p, a.name, resp.Status, statusText(again.Status, again.Error)))
			}
		}
	}
	switch {
	case len(refused) > 0:
		res.Status, res.Summary = Fail, "a firewall or bot manager refuses agents robots.txt allows: "+strings.Join(refused, "; ")
	case len(browserToo) > 0 || len(unsure) > 0:
		res.Status, res.Summary = NotSettled, strings.Join(append(browserToo, unsure...), "; ")
		if walled {
			res.Summary += ". The browser stand-in sends a browser's user agent over Go's TLS, which some firewalls (Cloudflare) refuse whatever the user agent, so a real browser may get through where agents don't"
		}
	case checked == 0 && len(skipped) > 0:
		res.Status, res.Summary = NotChecked, "no page answered the browser stand-in with a page (2xx) to compare agents against"
	case checked == 0:
		res.Status, res.Summary = NotChecked, "no page could be read as an agent"
		if k := keptText(keptOff, readBy, compared, probeKept); k != "" {
			res.Summary += ": " + k
		}
	default:
		var names []string
		for _, a := range agentUAs {
			if readBy[a.name] {
				names = append(names, a.name)
			}
		}
		res.Status, res.Summary = Pass, fmt.Sprintf("%d page reads as %s; none refused", checked, andList(names))
		if k := keptText(keptOff, readBy, compared, probeKept); k != "" {
			res.Summary += "; " + k
		}
	}
	res.Details = skipped
	r.add(res)
}

// keptText says which agents robots.txt kept out of blocking_layer's reads: out of every page compared, or off
// some of them, and the pages it kept the probe itself off. "" for none.
func keptText(keptOff map[string]int, readBy map[string]bool, compared, probeKept int) string {
	var all, some, out []string
	for _, a := range agentUAs {
		switch n := keptOff[a.name]; {
		case n == 0:
		case !readBy[a.name] && n == compared:
			all = append(all, a.name)
		default:
			some = append(some, fmt.Sprintf("%s off %d of %d pages", a.name, n, compared))
		}
	}
	if len(all) > 0 {
		out = append(out, "robots.txt keeps "+andList(all)+" out, so no page was read as "+map[bool]string{true: "them", false: "it"}[len(all) > 1])
	}
	if len(some) > 0 {
		out = append(out, "robots.txt keeps "+andList(some))
	}
	if probeKept > 0 {
		out = append(out, "robots.txt keeps the probe itself off pages it would compare")
	}
	return strings.Join(out, "; ")
}

// andList is "a", "a and b" or "a, b and c".
func andList(ss []string) string {
	if len(ss) < 2 {
		return strings.Join(ss, "")
	}
	return strings.Join(ss[:len(ss)-1], ", ") + " and " + ss[len(ss)-1]
}

// addOnce appends s to list unless it's there: two targets on one host (its home and its docs)
// read the same robots.txt, and a finding about "/" is said once.
func addOnce(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}
