package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
)

// A run opened a page when its fetch tool read it (a 2xx, or no status on a harness that reports
// none) or its shell fetched it through the proxy with a 2xx; pages are one by their key (no www.,
// lower case, no trailing slash, no query or fragment).
func TestPagesOpened(t *testing.T) {
	r := &rec.Record{Harness: rec.Harness{Name: "claude-code"},
		Fetches: []rec.Fetch{{URL: "https://WWW.Acme.example/Customers/Riverbank/?utm=x", Status: 200}, {URL: "https://acme.example/pricing", Status: 404}},
		Requests: []rec.Request{
			{Event: rec.Event{Source: "shell"}, Method: "GET", URL: "https://acme.example/vs/rivalco#top", Status: 200},
			{Event: rec.Event{Source: "shell"}, Method: "POST", URL: "https://acme.example/quickstart", Status: 200},
			{Event: rec.Event{Source: "harness"}, Method: "GET", URL: "https://acme.example/changelog", Status: 200},
			{Event: rec.Event{Source: "shell"}, Method: "GET", URL: "https://acme.example/blog", Status: 500},
		}}
	got := pagesOpened(r, "")
	for _, k := range []string{"acme.example/customers/riverbank", "acme.example/vs/rivalco"} {
		if !got[k] {
			t.Errorf("%s not opened: %v", k, got)
		}
	}
	if len(got) != 2 {
		t.Errorf("opened %v", got)
	}
	if pageKey("https://www.acme.example./Docs/") != "acme.example/docs" || pageKey("not a url") != "" || pageKey("https://acme.example:8443/docs") != "" {
		t.Error("pageKey")
	}
}

const blockCanary = "CANARY-7f3a-never-in-a-report"

// blockInventory is an inventory with a canary in every title and excerpt: 11 case studies, a
// comparison, a CLI page, and a page whose URL Read dropped.
func blockInventory(c *Config) *crawl.Inventory {
	inv := &crawl.Inventory{SchemaVersion: 1, CrawledAt: time.Now().UTC().Format(time.RFC3339), Crawler: "firecrawl", ContentHash: contentHash(c),
		Stopped: "done", Skipped: map[string]int{}}
	for i := range 11 {
		inv.Pages = append(inv.Pages, crawl.Entry{URL: fmt.Sprintf("https://www.acme.example/customers/c%02d", i), Kind: "case_study",
			Title: blockCanary, Excerpt: blockCanary, Surfaces: []string{}})
	}
	inv.Pages = append(inv.Pages,
		crawl.Entry{URL: "https://acme.example/vs/rivalco", Kind: "comparison", Title: blockCanary, Excerpt: blockCanary, Surfaces: []string{}},
		crawl.Entry{URL: "https://docs.acme.example/cli", Kind: "docs", Title: blockCanary, Excerpt: blockCanary, Surfaces: []string{"cli"}},
		crawl.Entry{URL: "", Kind: "pricing", Title: blockCanary, Excerpt: blockCanary, Surfaces: []string{}})
	return inv
}

// The block: pages by kind, each surface's and suggestible kind's URLs (at most 10, dropped URLs
// left out, URLs over 200 bytes counted but not listed, a kind with none []), how many task and pick runs opened any page of a kind (a run
// opening two counts once; an 11th page past the list counts), and never a title or excerpt.
func TestInventoryBlock(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	inv := blockInventory(c)
	task := []map[string]bool{
		{"acme.example/customers/c00": true, "acme.example/customers/c01": true, "docs.acme.example/cli": true},
		{"acme.example/customers/c10": true}, // past the listed 10
		{},
	}
	pick := []map[string]bool{{"acme.example/vs/rivalco": true}, {}}
	blk := inventoryBlock(inv, nil, task, pick)
	if blk.Pages != 13 || blk.ByKind["case_study"] != 11 || blk.ByKind["pricing"] != 0 {
		t.Errorf("pages %d, by kind %v", blk.Pages, blk.ByKind)
	}
	if cli := blk.Surfaces["cli"]; len(cli) != 1 || cli[0].TaskRunsOpened != 1 || cli[0].TaskRuns != 3 || blk.Surfaces["mcp"] == nil {
		t.Errorf("surfaces %+v", blk.Surfaces)
	}
	want := map[string][4]int{"case_study": {2, 3, 0, 2}, "comparison": {0, 3, 1, 2}, "pricing": {0, 3, 0, 2}}
	for _, ck := range blk.Content {
		if w, ok := want[ck.Kind]; ok && [4]int{ck.TaskRunsOpened, ck.TaskRuns, ck.PickRunsOpened, ck.PickRuns} != w {
			t.Errorf("%s: %+v", ck.Kind, ck)
		}
		if ck.URLs == nil || ck.Kind == "case_study" && len(ck.URLs) != 10 || ck.Kind == "pricing" && len(ck.URLs) != 0 {
			t.Errorf("%s urls %v", ck.Kind, ck.URLs)
		}
	}
	if len(blk.Content) != len(suggestible) {
		t.Errorf("content kinds %d", len(blk.Content))
	}
	b, _ := json.Marshal(blk)
	if strings.Contains(string(b), blockCanary) {
		t.Errorf("a crawled string in the block: %s", b)
	}
	// Out of scope, or a duplicate by key: left out. A URL over 200 bytes: counted, and its
	// opens, but not listed, as a kind's or a surface's.
	long := "https://acme.example/pricing/" + strings.Repeat("x", 240)
	inv.Pages = append(inv.Pages, crawl.Entry{URL: "https://rival.example/pricing", Kind: "pricing"},
		crawl.Entry{URL: long, Kind: "pricing", Surfaces: []string{"api"}},
		crawl.Entry{URL: "https://acme.example/vs/rivalco/", Kind: "comparison"})
	keep := func(u string) bool { return !strings.Contains(u, "rival.example/") }
	task = append(task, map[string]bool{pageKey(long): true})
	b2 := inventoryBlock(inv, keep, task, pick)
	if b2.Pages != 14 || b2.ByKind["pricing"] != 1 || b2.ByKind["comparison"] != 1 {
		t.Errorf("left out: %d pages, %v", b2.Pages, b2.ByKind)
	}
	if api := b2.Surfaces["api"]; len(api) != 0 {
		t.Errorf("a long URL listed for its surface: %+v", api)
	}
	pick = append(pick, map[string]bool{pageKey(long): true})
	b2 = inventoryBlock(inv, keep, task, pick)
	for _, ck := range b2.Content {
		if ck.Kind == "pricing" && (ck.URLs == nil || len(ck.URLs) != 0 || ck.TaskRunsOpened != 1 || ck.TaskRuns != 4 || ck.PickRunsOpened != 1) {
			t.Errorf("a long URL's kind: %+v", ck)
		}
	}
	if b, _ := json.Marshal(b2); strings.Contains(string(b), long) || !strings.Contains(string(b), `"kind":"pricing","urls":[]`) {
		t.Errorf("a long URL in the block, or urls not []: %s", b)
	}
}

// A listed URL is at most 200 bytes, 201 counted but not listed; a long URL takes none of the 10
// listed places; a page whose first URL is too long is listed by a later, shorter one, once, under
// its first entry's kind.
func TestInventoryBlockLongURLs(t *testing.T) {
	at := func(n int) string { // a URL of n bytes
		u := "https://acme.example/customers/"
		return u + strings.Repeat("y", n-len(u))
	}
	inv := &crawl.Inventory{}
	for i := range 3 {
		inv.Pages = append(inv.Pages, crawl.Entry{URL: at(201 + i), Kind: "case_study", Surfaces: []string{"cli"}})
	}
	inv.Pages = append(inv.Pages, crawl.Entry{URL: at(200), Kind: "case_study", Surfaces: []string{"cli"}})
	for i := range 10 {
		inv.Pages = append(inv.Pages, crawl.Entry{URL: fmt.Sprintf("https://acme.example/customers/c%02d", i), Kind: "case_study"})
	}
	inv.Pages = append(inv.Pages,
		crawl.Entry{URL: "https://acme.example/vs/rivalco?" + strings.Repeat("q", 220), Kind: "comparison"},
		crawl.Entry{URL: "https://acme.example/vs/rivalco", Kind: "docs", Surfaces: []string{"api"}},
		crawl.Entry{URL: "https://acme.example/vs/rivalco/", Kind: "comparison"})
	blk := inventoryBlock(inv, nil, nil, nil)
	if blk.Pages != 15 || blk.ByKind["case_study"] != 14 || blk.ByKind["comparison"] != 1 || blk.ByKind["docs"] != 0 {
		t.Errorf("pages %d, by kind %v", blk.Pages, blk.ByKind)
	}
	for _, ck := range blk.Content {
		switch ck.Kind {
		case "case_study":
			if len(ck.URLs) != 10 || ck.URLs[0] != at(200) {
				t.Errorf("case studies listed %d, first %q", len(ck.URLs), ck.URLs[0])
			}
		case "comparison":
			if len(ck.URLs) != 1 || ck.URLs[0] != "https://acme.example/vs/rivalco" {
				t.Errorf("comparison listed %v", ck.URLs)
			}
		}
	}
	if cli, api := blk.Surfaces["cli"], blk.Surfaces["api"]; len(cli) != 1 || cli[0].URL != at(200) || len(api) != 1 {
		t.Errorf("surfaces cli %+v, api %+v", cli, api)
	}
}

// -inventory: refused when unreadable or crawled for another scope (exit 2), copied into the run
// folder as read, not copied onto itself; the report carries the block, never a crawled string;
// the run folder's own inventory for another scope is left out with a warning; a stale one warns,
// and -report replaces an earlier run's inventory warnings.
func TestInventoryFlagAndReport(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	report := func(dir string, extra ...string) (int, Report, string) {
		var out, errb bytes.Buffer
		code := run(context.Background(), append([]string{"-config", examplePath, "-run-dir", dir, "-report", "-no-pick", "-json"}, extra...), &out, &errb)
		var rep Report
		json.Unmarshal(out.Bytes(), &rep)
		return code, rep, out.String() + errb.String()
	}
	newRun := func() string {
		dir := t.TempDir()
		if err := writeJSON(filepath.Join(dir, "probe.json"), &probe.Report{}); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	src := filepath.Join(t.TempDir(), "inv.json")
	writeJSON(src, blockInventory(c))
	dir := newRun()
	code, rep, out := report(dir, "-inventory", src)
	if code != 0 || rep.Inventory == nil || rep.Inventory.Pages != 13 || strings.Contains(out, blockCanary) {
		t.Fatalf("-inventory: exit %d, %+v: %s", code, rep.Inventory, out)
	}
	copied, err := crawl.Read(filepath.Join(dir, "inventory.json"))
	if err != nil || len(copied.Pages) != 14 {
		t.Errorf("not copied: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "inventory.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy's mode: %v %v", fi, err)
	}
	// Its own file: read, nothing rewritten.
	own := filepath.Join(dir, "inventory.json")
	before, _ := os.Stat(own)
	if code, rep, _ := report(dir, "-inventory", own); code != 0 || rep.Inventory == nil {
		t.Errorf("its own file: exit %d", code)
	}
	if after, _ := os.Stat(own); !after.ModTime().Equal(before.ModTime()) {
		t.Error("the run folder's own inventory was rewritten")
	}
	// Another scope: refused with -inventory; the run folder's left out, with a warning.
	other := blockInventory(c)
	other.ContentHash = "sha256:" + strings.Repeat("b", 64)
	otherFile := filepath.Join(t.TempDir(), "other.json")
	writeJSON(otherFile, other)
	if code, _, out := report(newRun(), "-inventory", otherFile); code != 2 || !strings.Contains(out, "another scope") {
		t.Errorf("another scope: exit %d: %s", code, out)
	}
	if code, _, _ := report(newRun(), "-inventory", filepath.Join(t.TempDir(), "missing.json")); code != 2 {
		t.Errorf("a missing -inventory: exit %d", code)
	}
	mism := newRun()
	writeJSON(filepath.Join(mism, "inventory.json"), other)
	if code, rep, _ := report(mism); code != 0 || rep.Inventory != nil || !strings.Contains(strings.Join(rep.Warnings, " "), "left out of the report") {
		t.Errorf("run folder's, another scope: exit %d, %+v, %q", code, rep.Inventory, rep.Warnings)
	}
	// Stale: warned; a later -report with a fresh one drops the old warning.
	stale := blockInventory(c)
	stale.CrawledAt = time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	sdir := newRun()
	writeJSON(filepath.Join(sdir, "inventory.json"), stale)
	_, rep, _ = report(sdir)
	writeJSON(filepath.Join(sdir, "report.json"), rep)
	if !strings.Contains(strings.Join(rep.Warnings, " "), "max_age_days") {
		t.Errorf("stale: %q", rep.Warnings)
	}
	writeJSON(filepath.Join(sdir, "inventory.json"), blockInventory(c))
	if _, rep, _ := report(sdir); strings.Contains(strings.Join(rep.Warnings, " "), "max_age_days") {
		t.Errorf("an earlier run's inventory warning kept: %q", rep.Warnings)
	}
}

// suite -mode pick -inventory refuses an inventory crawled for another scope.
func TestSuiteInventoryScope(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	other := blockInventory(c)
	other.ContentHash = "sha256:" + strings.Repeat("c", 64)
	f := filepath.Join(t.TempDir(), "other.json")
	writeJSON(f, other)
	example, _ := filepath.Abs(examplePath)
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"suite", "-config", example, "-mode", "pick", "-inventory", f, "--", "pick", "-h"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "another scope") {
		t.Errorf("exit %d: %s", code, errb.String())
	}
}
