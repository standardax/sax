package cursor

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// The live_*.jsonl fixtures are streams cursor-agent 2026.12.04-3564be9 printed in sax's live
// runs (sax/cursor:2026.12.04-3564be9-r7, model claude-sonnet-5-5-medium), trimmed: long strings
// are cut and thinking deltas thinned. Nothing in them is a credential.

func parseLive(t *testing.T, name string) turn {
	t.Helper()
	res, err := parse(fixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func narrations(r turn) []string {
	var out []string
	for _, n := range r.Events.Narrations {
		out = append(out, n.Text)
	}
	return out
}

func TestLiveNarrationsAndReply(t *testing.T) {
	res := parseLive(t, "live_narrate.jsonl")
	last := "`README.md`'s first line is: \"Live check workspace\"\n\nI also created `notes/hello.md` containing \"hi there\"."
	want := []string{"I'll create `notes/hello.md` with the Write tool.", "Next, I'll read `README.md`.", last}
	if got := narrations(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("narrations %q", got)
	}
	// The result's text runs every narration together; the reply is the text after the last call.
	if res.Reply != last {
		t.Fatalf("reply %q", res.Reply)
	}
	if got := edits(res.TurnResult); !reflect.DeepEqual(got, []edit{{"notes/hello.md", "create"}}) {
		t.Fatalf("edits %v", got)
	}
	if len(res.Events.Reads) != 1 || res.Events.Reads[0].Path != "/work/README.md" {
		t.Fatalf("reads %+v", res.Events.Reads)
	}
	if res.displayName != "Claude Sonnet 5.5 300K Medium" || res.sessionID != "e35c7d20-0000-4000-a000-00000000004e" {
		t.Fatalf("model %q session %q", res.displayName, res.sessionID)
	}
	// inputTokens excludes the cache's reads and writes.
	if !res.hasUsage || res.usage != (rec.Usage{Input: 8 + 39395 + 333, Cached: 39395, CacheWrite: 333, Output: 207}) {
		t.Fatalf("usage %+v", res.usage)
	}

	// A turn that ends in a tool call replies with its last narration, never the result's text,
	// which would repeat every narration before it.
	var cut [][]byte
	for _, l := range bytes.Split(fixture(t, "live_narrate.jsonl"), []byte("\n")) {
		if !bytes.Contains(l, []byte("first line is")) || bytes.HasPrefix(l, []byte(`{"type":"result"`)) {
			cut = append(cut, l)
		}
	}
	r, err := Parse(bytes.Join(cut, []byte("\n")))
	if err != nil || r.Reply != "Next, I'll read `README.md`." {
		t.Fatalf("ended in a call: %v %q", err, r.Reply)
	}
}

func TestLiveSearch(t *testing.T) {
	res := parseLive(t, "live_search.jsonl")
	s := res.Events.Searches
	if len(s) != 3 {
		t.Fatalf("searches %+v", s)
	}
	var queries []string
	for _, x := range s {
		queries = append(queries, x.Query)
	}
	// Parse has no arrival times, so the two searches run at once are in the order they finished.
	if !reflect.DeepEqual(queries, []string{
		"Findly JavaScript SDK @findly/core search extract docs 2026",
		"best web search API for AI agents 2026 Findly Seekwell Bravura Search Crawlkit comparison",
		"seekwell-js TypeScript SDK search contents text highlights example docs 2026",
	}) {
		t.Fatalf("queries %q", queries)
	}
	// The listing's links come first, in order, then the pages read in full that it didn't list.
	first := s[1]
	if !reflect.DeepEqual(first.Results, []string{
		"https://benchmarks.example/web-search/seekwell-vs-findly-vs-crawlkit",
		"https://agents-guide.example/guides/comparisons/best-web-search-apis-for-ai-agents-2026",
		"https://benchmarks.example/web-search/fastest-search-api",
		"https://www.context.example/blog/best-web-search-apis-2026",
		"https://www.findly.example/blog/findly-vs-seekwell-vs-parallax-vs-crawlkit-vs-perplexa-vs-bravura-choosing-the-right-web-search-api",
	}) {
		t.Fatalf("results %q", first.Results)
	}
	if first.Hits[0].Title != "Seekwell vs Findly vs Crawlkit, Independently Benchmarked, 2026 | Benchmarks" || len(first.Hits) != 5+3 {
		t.Fatalf("hits %+v", first.Hits)
	}
	if !strings.HasPrefix(first.Text, "For most AI agents, use Seekwell") || strings.Contains(first.Text, "Links:") {
		t.Fatalf("text %q", first.Text)
	}
	if !reflect.DeepEqual(first.Domains, []string{"benchmarks.example", "agents-guide.example", "context.example", "findly.example"}) {
		t.Fatalf("domains %q", first.Domains)
	}
	// A link with no title is still a result.
	if s[2].Results[1] != "https://raw.example/seekwell-labs/seekwell-js/v2.19.0/src/index.ts" {
		t.Fatalf("untitled link %q", s[2].Results)
	}
	// Listing the MCP tools isn't an event; nothing else was called.
	if len(res.Events.ToolCalls) != 0 || len(res.Events.Fetches) != 0 || len(res.Events.Commands) != 0 {
		t.Fatalf("events %+v", res.Events)
	}
	if n := narrations(res); len(n) != 1 || res.Reply != n[0] || !strings.HasPrefix(res.Reply, "**Recommendation: Seekwell.**") {
		t.Fatalf("reply %q", res.Reply)
	}
	if res.usage != (rec.Usage{Input: 10 + 62084 + 13923, Cached: 62084, CacheWrite: 13923, Output: 1624}) {
		t.Fatalf("usage %+v", res.usage)
	}
}

func TestLiveMCPFetchAndResume(t *testing.T) {
	res := parseLive(t, "live_mcp_fetch.jsonl")
	tc := res.Events.ToolCalls
	if len(tc) != 1 || tc[0].Server != "seekwell" || tc[0].Tool != "web_search_seekwell" || tc[0].IsError ||
		string(tc[0].Args) != `{"query":"Go 1.18 release notes official page","numResults":3}` ||
		!strings.HasPrefix(string(tc[0].Result), `{"text":"Title: Go 1.18 Release Notes`) {
		t.Fatalf("tool calls %+v", tc)
	}
	f := res.Events.Fetches
	if len(f) != 1 || f[0].URL != "https://go.dev/doc/go1.18" || f[0].Status != 200 || f[0].Note != "" {
		t.Fatalf("fetches %+v", f)
	}
	// Cursor saves a fetched page to a file and the agent reads it from there.
	if r := res.Events.Reads; len(r) != 1 || !strings.HasPrefix(r[0].Path, "/home/agent/.cursor/projects/work/agent-tools/") {
		t.Fatalf("reads %+v", r)
	}
	if !strings.HasPrefix(res.Reply, "Go 1.18 added generics") {
		t.Fatalf("reply %q", res.Reply)
	}

	// The second turn resumes the chat: the same session, its own reply and usage.
	next := parseLive(t, "live_resume.jsonl")
	if next.sessionID != res.sessionID || !strings.HasPrefix(next.Reply, "March 2022") ||
		next.usage != (rec.Usage{Input: 4 + 19809 + 337, Cached: 19809, CacheWrite: 337, Output: 39}) {
		t.Fatalf("resume %q %q %+v", next.sessionID, next.Reply, next.usage)
	}
}

func TestLiveShellAndEdits(t *testing.T) {
	res := parseLive(t, "live_shell.jsonl")
	c := res.Events.Commands
	if len(c) != 1 || c[0].ExitCode != 0 || !strings.HasPrefix(c[0].Line, "mkdir -p research && curl -s https://api.seekwell.example/search") ||
		strings.Count(c[0].Output, "https://go.dev/") != 3 {
		t.Fatalf("commands %+v", c)
	}
	res = parseLive(t, "live_edit.jsonl")
	// Cursor writes and edits with one tool: no content before is a create, content before a modify.
	if got := edits(res.TurnResult); !reflect.DeepEqual(got, []edit{{"notes/hello.md", "create"}, {"notes/hello.md", "modify"}}) {
		t.Fatalf("edits %v", got)
	}
}
