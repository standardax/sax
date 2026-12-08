package probe

import (
	"strings"
	"testing"
)

// The docs host's llms.txt links only to a sibling domain that redirects every page back to the
// docs: docs-redirects reads those links, whatever their host, and fails on the redirect.
func TestDocsLLMSLinksToSiblingHost(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n",
		docsLLMS: "# Vendor docs\n- [Quickstart](http://docs.vendor-alt.test/quickstart)\n- [Agents](http://docs.vendor-alt.test/agents)\n"}
	rs, rep := probeSite(t, s, false)
	r := want(t, rs, "docs-redirects", Fail)
	if !strings.Contains(r.Summary, "http://docs.vendor-alt.test/quickstart redirects (301) to http://docs.vendor.test/quickstart") {
		t.Errorf("summary: %s", r.Summary)
	}
	if len(r.Evidence) == 0 {
		t.Fatal("no evidence")
	}
	for _, n := range r.Evidence {
		if e := rep.Exchanges[n-1]; e.Check != "docs-redirects" || !strings.Contains(e.URL, "vendor-alt.test") {
			t.Errorf("evidence %d: %+v", n, e)
		}
	}
}

// A third party's own redirect (a chat invite link to its app) isn't the vendor's docs: listed,
// never failed.
func TestThirdPartyRedirectNotCounted(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n",
		docsLLMS: "# Vendor docs\n- [Quickstart](http://docs.vendor.test/quickstart)\n- [Chat](http://chat.othervendor.test/x)\n"}
	rs, _ := probeSite(t, s, false)
	r := want(t, rs, "docs-redirects", Pass)
	if !strings.Contains(r.Summary, "no vendor docs URL redirects") || len(r.Details) != 1 ||
		!strings.Contains(r.Details[0], "not the vendor's, not counted: http://chat.othervendor.test/x redirects (302)") {
		t.Errorf("%s / %q", r.Summary, r.Details)
	}
}

// A sibling domain named in vendor.json's domains is the vendor's: its pages are read as docs.
func TestDomainsMakeAHostTheVendors(t *testing.T) {
	r := &run{t: Target{Domains: []string{" vendor-alt.test "}}}
	if !r.vendorHost("docs.vendor-alt.test:443") || r.vendorHost("othervendor.test") {
		t.Error("vendorHost doesn't read Domains")
	}
}

// At most LinksPerLLMS links from one llms.txt: up to 3 of the vendor's first, then one on each
// other host, then the rest in order.
func TestLLMSLinksCappedPerFile(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Vendor docs\n")
	for i := 0; i < 10; i++ {
		b.WriteString("- [p](http://docs.vendor.test/p" + string(rune('a'+i)) + ")\n")
	}
	for _, h := range []string{"a", "b", "c"} {
		for i := 0; i < 5; i++ {
			b.WriteString("- [x](http://" + h + ".othervendor.test/x" + string(rune('a'+i)) + ")\n")
		}
	}
	s := &site{robots: "User-agent: *\nAllow: /\n", docsLLMS: b.String()}
	probeSite(t, s, false)
	var docs, other []string
	for _, q := range s.requests {
		h := strings.Split(q.Host, ":")[0]
		switch {
		case h == "docs.vendor.test" && strings.HasPrefix(q.URL.Path, "/p"):
			docs = append(docs, q.URL.Path)
		case strings.HasSuffix(h, ".othervendor.test") && q.URL.Path != "/robots.txt":
			other = append(other, h+q.URL.Path)
		}
	}
	if strings.Join(docs, ",") != "/pa,/pb,/pc" || strings.Join(other, ",") != "a.othervendor.test/xa,b.othervendor.test/xa" {
		t.Errorf("docs %v, others %v", docs, other)
	}
}

// robots.txt on the linked host is obeyed: a disallowed link isn't requested, and settles nothing.
func TestLinkedHostRobotsObeyed(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n", altRobots: "User-agent: *\nDisallow: /\n",
		docsLLMS: "# Vendor docs\n- [Quickstart](http://docs.vendor-alt.test/quickstart)\n"}
	rs, _ := probeSite(t, s, false)
	if r := want(t, rs, "docs-redirects", Pass); !strings.Contains(strings.Join(r.Details, "\n"), "not read: http://docs.vendor-alt.test/quickstart") {
		t.Errorf("details: %q", r.Details)
	}
	for _, q := range s.requests {
		if strings.HasPrefix(q.Host, "docs.vendor-alt.test") && q.URL.Path != "/robots.txt" {
			t.Errorf("requested %s on a host whose robots.txt disallows it", q.URL.Path)
		}
	}
}

// An http link is read as https, as an agent's fetch tool upgrades it, so the envelope (HTTPS
// only) still reads it.
func TestHTTPLinksReadAsHTTPS(t *testing.T) {
	r := &run{c: New(Options{}), t: Target{Main: "https://vendor.test/"}}
	vendor, other := r.pickLinks([]string{"http://docs.vendor-alt.test/a"}, map[string]bool{}, 10)
	if len(vendor) != 0 || len(other) != 1 || other[0] != "https://docs.vendor-alt.test/a" {
		t.Errorf("%v %v", vendor, other)
	}
}
