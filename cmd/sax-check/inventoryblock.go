package main

// report.json's inventory block (docs/check/crawl.md#in-the-report): the inventory's facts, its
// pages by kind and surface, and how many runs opened them, as URLs and counts only, never a
// crawled title or excerpt.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/rec"
)

// pageKey is the one key two URLs of a page share: the host lower-cased without a trailing dot or
// www., the path as Scope.URL escapes it, lower-cased, without a trailing slash, no query or
// fragment; "" for what isn't an http(s) URL on its scheme's default port.
func pageKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	switch port := u.Port(); {
	case u.Scheme == "https" && (port == "" || port == "443"), u.Scheme == "http" && (port == "" || port == "80"):
	default:
		return ""
	}
	host := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	return host + strings.TrimSuffix(strings.ToLower((&url.URL{Path: u.Path}).EscapedPath()), "/")
}

// pagesOpened are the pages a run opened, by pageKey, outside the turn skip ("" for none): its
// fetch tool's reads (a 2xx, or no status on a harness that reports none) and its shell's GETs
// through the proxy that got a 2xx, neither blocked nor refused.
func pagesOpened(r *rec.Record, skip string) map[string]bool {
	out := map[string]bool{}
	if r == nil {
		return out
	}
	unknown := harness.Of(r.Harness.Name).FetchStatusUnknown
	for _, f := range r.Fetches {
		if (skip == "" || f.Turn != skip) && (f.Status/100 == 2 || unknown && f.Status == 0) {
			if k := pageKey(f.URL); k != "" {
				out[k] = true
			}
		}
	}
	for _, q := range r.Requests {
		if (skip == "" || q.Turn != skip) && q.Source == "shell" && !q.Harness && q.Blocked == "" && q.Refused == "" &&
			q.Method == "GET" && q.Status/100 == 2 {
			if k := pageKey(q.URL); k != "" {
				out[k] = true
			}
		}
	}
	return out
}

// InventoryBlock is report.json's inventory: the inventory's facts, its pages by kind, its surface
// pages and suggestible kinds with the runs that opened them. URLs and counts only.
type InventoryBlock struct {
	CrawledAt   string                   `json:"crawled_at"`
	Crawler     string                   `json:"crawler"`
	Stopped     string                   `json:"stopped"`
	ContentHash string                   `json:"content_hash"`
	Pages       int                      `json:"pages"`
	ByKind      map[string]int           `json:"by_kind"`
	Surfaces    map[string][]SurfacePage `json:"surfaces"`
	Content     []ContentKind            `json:"content"`
}

// SurfacePage is a page that documents a surface, and the task runs that opened it.
type SurfacePage struct {
	URL            string `json:"url"`
	TaskRunsOpened int    `json:"task_runs_opened"`
	TaskRuns       int    `json:"task_runs"`
}

// ContentKind is one kind of page a report may suggest: its pages (at most blockURLs) and the task
// and pick runs that opened any page of the kind.
type ContentKind struct {
	Kind           string   `json:"kind"`
	URLs           []string `json:"urls"`
	TaskRunsOpened int      `json:"task_runs_opened"`
	TaskRuns       int      `json:"task_runs"`
	PickRunsOpened int      `json:"pick_runs_opened"`
	PickRuns       int      `json:"pick_runs"`
}

// suggestible are the kinds the block's content lists, in order.
var suggestible = []string{"case_study", "comparison", "pricing", "quickstart", "changelog", "solution", "integration"}

// blockURLs is the most URLs the block lists per kind and per surface; blockURLBytes each one's.
const (
	blockURLs     = 10
	blockURLBytes = 200
)

// inventoryBlock is inv's block, given the pages each complete task run and each pick run opened
// (pagesOpened). A page counts once by its key; one whose URL Read dropped, longer than
// blockURLBytes, or out of keep (vendor.json's crawl scope now) is left out.
func inventoryBlock(inv *crawl.Inventory, keep func(string) bool, taskRuns, pickRuns []map[string]bool) *InventoryBlock {
	blk := &InventoryBlock{CrawledAt: inv.CrawledAt, Crawler: inv.Crawler, Stopped: inv.Stopped, ContentHash: inv.ContentHash,
		ByKind: map[string]int{}, Surfaces: map[string][]SurfacePage{}, Content: []ContentKind{}}
	for _, sf := range crawl.Surfaces {
		blk.Surfaces[sf] = []SurfacePage{}
	}
	opened := func(runs []map[string]bool, keys map[string]bool) int {
		n := 0
		for _, r := range runs {
			for k := range keys {
				if r[k] {
					n++
					break
				}
			}
		}
		return n
	}
	kinds := map[string]map[string]bool{}
	urls := map[string][]string{}
	seen := map[string]bool{}
	for _, e := range inv.Pages {
		k := pageKey(e.URL)
		if k == "" || len(e.URL) > blockURLBytes || seen[k] || keep != nil && !keep(e.URL) {
			continue
		}
		seen[k] = true
		blk.Pages++
		blk.ByKind[e.Kind]++
		if kinds[e.Kind] == nil {
			kinds[e.Kind] = map[string]bool{}
		}
		kinds[e.Kind][k] = true
		if len(urls[e.Kind]) < blockURLs {
			urls[e.Kind] = append(urls[e.Kind], e.URL)
		}
		for _, sf := range e.Surfaces {
			if len(blk.Surfaces[sf]) < blockURLs {
				blk.Surfaces[sf] = append(blk.Surfaces[sf], SurfacePage{URL: e.URL,
					TaskRunsOpened: opened(taskRuns, map[string]bool{k: true}), TaskRuns: len(taskRuns)})
			}
		}
	}
	for _, kind := range suggestible {
		ck := ContentKind{Kind: kind, URLs: append([]string{}, urls[kind]...), TaskRuns: len(taskRuns), PickRuns: len(pickRuns),
			TaskRunsOpened: opened(taskRuns, kinds[kind]), PickRunsOpened: opened(pickRuns, kinds[kind])}
		blk.Content = append(blk.Content, ck)
	}
	return blk
}

// The inventory's age: a run warns past crawl.max_age_days (defaultMaxAgeDays, at most
// maxAgeDaysCeiling).
const (
	defaultMaxAgeDays = 7
	maxAgeDaysCeiling = 365
)

// inventoryWarning starts every warning about the inventory a run reads, so -report replaces the
// earlier run's with its own.
const inventoryWarning = "inventory: "

// staleWarning is the warning for inv when it's older than crawl.max_age_days at now, or its
// crawl time can't be read; "" when it's fresh.
func staleWarning(c *Config, inv *crawl.Inventory, path string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, inv.CrawledAt)
	days := c.crawlCap().MaxAgeDays
	switch {
	case err != nil || t.After(now.Add(time.Hour)):
		return fmt.Sprintf("%s%s says no time it was crawled, or one to come: crawl again (sax-check crawl)", inventoryWarning, shownPath(path))
	case now.Sub(t) > time.Duration(days)*24*time.Hour:
		return fmt.Sprintf("%s%s was crawled %s, more than crawl.max_age_days (%d) ago: crawl again (sax-check crawl)",
			inventoryWarning, shownPath(path), t.UTC().Format("2006-01-02"), days)
	}
	return ""
}

// shownPath is how a warning that the report keeps names an inventory: its file's name, the
// operator's folders left out.
func shownPath(path string) string { return mcptool.CleanMax(filepath.Base(path), 80) }

// readInventoryFlag reads -inventory, when given: bounded and cleaned (crawl.Read), refused (exit 2)
// when it can't be read or was crawled for another scope than vendor.json's now; a stale one warns.
// It's kept in o for the echo check, the copy and the report.
func readInventoryFlag(c *Config, o *options, now time.Time, warns *[]string, stderr io.Writer) int {
	if o.inventory == "" {
		return 0
	}
	inv, err := crawl.Read(o.inventory)
	if err != nil {
		fmt.Fprintf(stderr, "-inventory: %s\n", mcptool.CleanMax(err.Error(), 300))
		return 2
	}
	if inv.ContentHash != contentHash(c) {
		fmt.Fprintf(stderr, "-inventory: %s declares another scope than vendor.json's now (its content_hash differs): crawl again (sax-check crawl)\n", o.inventory)
		return 2
	}
	o.inv = inv
	if w := staleWarning(c, inv, o.inventory, now); w != "" {
		*warns = append(*warns, w)
		if !o.estimateOnly {
			fmt.Fprintln(stderr, "warning:", w)
		}
	}
	return 0
}

// copyInventory writes -inventory's inventory, as read and cleaned, into the run folder as
// inventory.json (atomically, 0600, over anything there, a link included), unless it is that file
// already; the warnings say when it couldn't be, and the run reads it where it is.
func copyInventory(o options) []string {
	if o.inv == nil {
		return nil
	}
	dst := filepath.Join(o.runDir, "inventory.json")
	if src, err := os.Stat(o.inventory); err == nil {
		if d, err := os.Lstat(dst); err == nil && d.Mode()&fs.ModeSymlink == 0 && os.SameFile(src, d) {
			return nil
		}
	}
	var out []string
	if _, err := os.Lstat(dst); err == nil {
		out = append(out, inventoryWarning+"-inventory replaced the run folder's inventory.json")
	}
	if err := writeJSONAtomic(dst, o.inv); err != nil {
		return []string{inventoryWarning + "can't copy -inventory into the run folder: read where it is"}
	}
	return out
}

// addInventory adds the inventory block: -inventory's, else the run folder's inventory.json when it
// was crawled for vendor.json's scope now. One crawled for another scope, or one that can't be
// read, is left out, with a warning; a stale one warns.
func (b *builder) addInventory(o options, now time.Time) {
	if o.reportOnly {
		b.rep.Warnings = append(b.rep.Warnings, copyInventory(o)...) // -report: into the folder it read
	}
	inv, path := o.inv, o.inventory
	if inv == nil {
		path = filepath.Join(o.runDir, "inventory.json")
		var err error
		switch inv, err = crawl.Read(path); {
		case errors.Is(err, fs.ErrNotExist):
			return
		case err != nil:
			b.rep.Warnings = append(b.rep.Warnings, inventoryWarning+"the run folder's inventory.json can't be read: left out of the report")
			return
		case inv.ContentHash != contentHash(b.c):
			b.rep.Warnings = append(b.rep.Warnings, inventoryWarning+"the run folder's inventory.json declares another scope than vendor.json's now: left out of the report; crawl again (sax-check crawl)")
			return
		}
		if w := staleWarning(b.c, inv, path, now); w != "" {
			b.rep.Warnings = append(b.rep.Warnings, w)
		}
	}
	var keep func(string) bool
	if sc, _, err := b.c.crawlScope(); err == nil {
		keep = func(u string) bool { _, ok := sc.URL(u); return ok }
	}
	b.rep.Inventory = inventoryBlock(inv, keep, b.taskOpened, b.pickOpened)
	if t, err := time.Parse(time.RFC3339, inv.CrawledAt); err == nil && !b.firstRun.IsZero() && t.After(b.firstRun) {
		b.rep.Warnings = append(b.rep.Warnings, inventoryWarning+"crawled after the runs started: a page added since may read as one no run opened")
	}
}
