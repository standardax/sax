package measure

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

func pair(i int, outcome string, base, cand bool, overlay int, webTools ...string) fixPair {
	c := fixRun{Passed: cand, WebTools: webTools}
	if overlay > 0 {
		c.Replay = map[string]int{"overlay": overlay, "hit": 2}
	}
	return fixPair{I: i, Outcome: outcome, Baseline: fixRun{Passed: base}, Candidate: c}
}

// A candidate's pages no candidate run fetched through the proxy can't be tested: the reason says
// how many runs, and names the runs that read the hosts with their own web tools.
func TestPagesReach(t *testing.T) {
	hosts := []string{"docs.acme.example"}
	none := []fixPair{pair(0, "tie", true, true, 0), pair(1, "win", false, true, 0, `search "site:docs.acme.example x"`), pair(2, "dropped", false, false, 0)}
	pr := pagesReach(hosts, true, "codex", none)
	if pr.Runs != 2 || pr.Fetched != 0 || pr.WebTools != 1 ||
		pr.NotTestable != "no candidate run fetched a candidate page through sax's proxy (0 of 2 on Codex); 1 candidate run of 2 searched or fetched docs.acme.example with Codex's own web tools, which read the live pages, not the candidate's" {
		t.Errorf("none fetched: %+v", pr)
	}
	// Beside a shim, the pages untested leave the comparison to the shim: a note.
	if pr := pagesReach(hosts, false, "codex", none); pr.NotTestable != "" || !strings.Contains(pr.Note, "other inputs only") {
		t.Errorf("with a shim: %+v", pr)
	}
	// The pairs whose candidate fetched a page are compared apart.
	some := []fixPair{pair(0, "win", false, true, 3), pair(1, "loss", true, false, 2), pair(2, "tie", true, true, 1), pair(3, "win", false, true, 0)}
	pr = pagesReach(hosts, true, "codex", some)
	if pr.NotTestable != "" || pr.Fetched != 3 || pr.Exposed != (FixExposed{Pairs: 3, BaselinePassed: 2, CandidatePassed: 2, Wins: 1, Losses: 1}) {
		t.Errorf("some fetched: %+v", pr)
	}
	// No pair counted (every one dropped): nothing to say of the pages.
	if pr := pagesReach(hosts, true, "codex", none[2:]); pr.Runs != 0 || pr.NotTestable != "" {
		t.Errorf("no pairs: %+v", pr)
	}
	if pagesReach(nil, true, "codex", some) != nil {
		t.Error("a candidate without pages has a reach")
	}
}

// What of a run's web tools touched the candidate pages' hosts, in the shapes each harness records.
func TestWebToolsOn(t *testing.T) {
	hosts := fixPageHosts([]FixPage{{Prefix: "https://docs.acme.example/"}}, []FixPageURL{{Origin: "https://help.acme.example"}})
	if !reflect.DeepEqual(hosts, []string{"docs.acme.example", "help.acme.example"}) {
		t.Fatalf("hosts %v", hosts)
	}
	codex := &rec.Record{Harness: rec.Harness{Name: "codex"},
		Searches: []rec.Search{
			{Query: "site:acme.example webhooks"}, // a site: operator over the hosts' domain
			{Query: "acme api", Results: []string{"https://www.acme.example/blog"}, Domains: []string{"acme.example"}}, // the domain from a result's URL: another host
			{Query: "acme retries", Results: []string{"https://docs.acme.example/retries"}},
		},
		Fetches: []rec.Fetch{
			{Event: rec.Event{Source: "harness"}, URL: "https://docs.acme.example/llms.txt", Status: 0},
			{Event: rec.Event{Source: "browser"}, URL: "https://docs.acme.example/x", Status: 200}, // through the proxy
		}}
	want := []string{`search "site:acme.example webhooks"`, `search "acme retries"`, "fetch https://docs.acme.example/llms.txt"}
	if got := webToolsOn(codex, hosts); !reflect.DeepEqual(got, want) {
		t.Errorf("codex: %q", got)
	}
	// A bare suffix covers nothing: site:com isn't aimed at the pages.
	broad := &rec.Record{Harness: rec.Harness{Name: "codex"}, Searches: []rec.Search{{Query: "acme site:com"}, {Query: "site:example webhooks"}}}
	if got := webToolsOn(broad, hosts); len(got) != 0 {
		t.Errorf("a bare suffix: %q", got)
	}
	// agy's results are redirects whose labels name only the domain: its site counts.
	agy := &rec.Record{Harness: rec.Harness{Name: "agy"}, Searches: []rec.Search{{Query: "acme webhook payload",
		Results: []string{"https://vertexaisearch.cloud.google.com/grounding-api-redirect/R1"}, Domains: []string{"acme.example"}}}}
	if got := webToolsOn(agy, hosts); len(got) != 1 {
		t.Errorf("agy: %q", got)
	}
	// Claude Code's WebFetch goes through the proxy: only its search counts.
	cc := &rec.Record{Harness: rec.Harness{Name: "claude-code"},
		Searches: []rec.Search{{Query: "other", Results: []string{"https://elsewhere.example/"}}},
		Fetches:  []rec.Fetch{{Event: rec.Event{Source: "harness"}, URL: "https://docs.acme.example/a", Status: 200}}}
	if got := webToolsOn(cc, hosts); len(got) != 0 {
		t.Errorf("claude code: %q", got)
	}
}

// A fix.json written before the reach was read gets it when reported, from its candidate records.
func TestFixFolderReach(t *testing.T) {
	out := FixOutput{Harness: "codex", Manifest: fixManifest{Pages: []fixManifestPage{{FixPage: FixPage{Prefix: "https://docs.acme.example/"}}}},
		Pairs: []fixPair{pair(0, "tie", false, false, 0), pair(1, "win", false, true, 2)}}
	fixFolderReach(&out, func(arm string, i int) *rec.Record {
		if arm != "candidate" || i != 0 {
			return nil
		}
		return &rec.Record{Harness: rec.Harness{Name: "codex"}, Searches: []rec.Search{{Query: "site:docs.acme.example retries"}}}
	})
	if pr := out.Pages; pr == nil || pr.Runs != 2 || pr.Fetched != 1 || pr.WebTools != 1 || pr.Exposed.Wins != 1 {
		t.Errorf("reach %+v", out.Pages)
	}
}

// A candidate page World.Prepare's or a grader's request got isn't one the agent read.
func TestReplayCountsLeaveSetupOut(t *testing.T) {
	counts, _ := replayCounts([]rec.Request{
		{Event: rec.Event{Source: "prepare"}, Replay: "overlay", URL: "https://docs.acme.example/a"},
		{Event: rec.Event{Source: "grade"}, Replay: "overlay", URL: "https://docs.acme.example/a"},
		{Event: rec.Event{Source: "shell"}, Replay: "hit", URL: "https://docs.acme.example/b"},
	})
	if counts["overlay"] != 0 || counts["hit"] != 1 {
		t.Errorf("counts %v", counts)
	}
}
