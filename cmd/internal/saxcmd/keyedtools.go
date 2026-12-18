package saxcmd

// The MCP tool checks on sax's own tools/list in a keyed run: when the static probe, which never
// sends a credential, was asked to sign in before it could list the tools, the pages a keyed run
// listed itself before its first turn (record.json's tools_list, the runner's Spec.ListTools) are
// read instead, and each row says so. The record's requests are never read for it: an agent's own
// tools/list there is the agent's, not sax's.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/mcptool"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/results"
)

// keyedSource starts every row the keyed list decides.
const keyedSource = "from the keyed run's tools/list (sax lists the tools itself through the run's proxy, which swaps the key in; the probe, which sends no credential, was asked to sign in): "

// keyedList is sax's own tools/list in one keyed run: the run folder, relative to the report's
// run folder with forward slashes, and the pages it read.
type keyedList struct {
	dir  string
	list *results.ToolsList
}

// keepKeyed keeps a mode's lists when they're keyed runs' (loadRuns).
func (b *builder) keepKeyed(dir string, rs []results.Run) {
	if filepath.Base(dir) != modeKeyed {
		return
	}
	for _, r := range rs {
		if r.Record == nil || r.Classification != nil || r.Record.Keyless != nil || r.Record.ToolsList == nil {
			continue
		}
		rel, err := filepath.Rel(filepath.Dir(dir), r.Dir)
		if err != nil {
			continue
		}
		b.keyed = append(b.keyed, keyedList{dir: filepath.ToSlash(rel), list: r.Record.ToolsList})
	}
}

// keyedPick is the list the checks read: of the lists of vendor.json's mcp with a page, the first
// whole one in folder order, else the first; and why there's none.
func keyedPick(ls []keyedList, mcpURL string) (keyedList, string) {
	ls = slices.Clone(ls) // sorted here, never the caller's
	slices.SortStableFunc(ls, func(a, b keyedList) int { return strings.Compare(a.dir, b.dir) })
	var first *keyedList
	why := "; no keyed run listed the tools"
	for i, l := range ls {
		switch {
		case l.list.URL != mcpURL:
		case len(l.list.Pages) == 0:
			if first == nil && strings.HasPrefix(why, "; no keyed run") {
				why = "; sax's own tools/list in the keyed runs read no page (" + mcptool.Clean(cmp.Or(l.list.Partial, "no reason recorded")) + ")"
			}
		case l.list.Partial == "":
			return l, ""
		case first == nil:
			first = &ls[i]
		}
	}
	if first != nil {
		return *first, ""
	}
	return keyedList{}, why
}

// addKeyedTools runs the MCP tool checks on sax's own tools/list in a keyed run when the probe was
// asked to sign in before listing the tools and so ran none (keyedPick). Each row says where its
// list came from and names the record.
func (b *builder) addKeyedTools() {
	if b.c.MCP == "" || b.probe == nil {
		return
	}
	listing, ok := b.probeOf(checkcatalog.ListingKeyless)
	if !ok || !probe.ListingAsksSignIn(listing) {
		return
	}
	for _, r := range b.probe.Results {
		if mcpToolCheck(r.ID) {
			return // the probe read a list after all: it stands
		}
	}
	l, why := keyedPick(b.keyed, b.c.MCP)
	if l.list == nil {
		b.keyedNone = why
		return
	}
	var raw []json.RawMessage
	info := mcptool.ListInfo{Pages: len(l.list.Pages), Partial: mcptool.Clean(l.list.Partial), RelistFailed: mcptool.Clean(l.list.RelistFailed)}
	for i, pg := range l.list.Pages {
		p, ok := mcptool.ReadPage(pg)
		if !ok {
			// The runner keeps only pages with a tools array: one that no longer reads ends the list here.
			info.Pages, info.Partial = i, fmt.Sprintf("page %d of the record can't be read back", i+1)
			break
		}
		if i == 0 {
			info.FirstPage = len(p.Tools)
		}
		raw = append(raw, p.Tools...)
	}
	if info.Pages == 0 {
		b.keyedNone = "; sax's own tools/list in the keyed runs read no page (" + info.Partial + ")"
		return
	}
	if p, ok := mcptool.ReadPage(l.list.Relisted); ok && info.Partial == "" {
		info.Relisted = mcptool.Parse(p.Tools)
	}
	ev := []string{l.dir + "/record.json#tools_list"}
	b.keyedTools = map[string]probe.Result{}
	for _, res := range mcptool.Check(mcptool.Parse(raw), info) {
		r := probe.Result{ID: res.Check, Stage: "Connect", Status: string(res.Status), Hard: mcptool.Hard(res.Check),
			Summary: keyedSource + res.Summary, Details: res.Details}
		b.keyedTools[r.ID] = r
		b.add(probeFinding(r, ev))
	}
}
