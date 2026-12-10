package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
)

// The fixtures under testdata/rollouts are a Codex stream and its rollout each (the rollout holding
// only the lines sax reads): storefront, a pick with two search batches; extract, a build with a
// search, then two finds in one call, of which the stream names one, without its page; and
// author-site, a pick with a call that opens two results by reference and searches a batch, of
// which the stream names only the search.

// isRolloutNote reports whether n is the note that the turn's web reads are the stream's alone.
func isRolloutNote(n string) bool {
	return strings.HasPrefix(n, "codex: the turn's web reads are the stream's alone")
}

// rolloutNoted reports whether r has the rollout note, once-only, and it says why.
func rolloutNoted(r harness.TurnResult, why string) bool {
	return slices.ContainsFunc(r.NoteOnce, func(n string) bool { return isRolloutNote(n) && strings.Contains(n, why) })
}

func rolloutTurn(t *testing.T, name string) harness.TurnResult {
	t.Helper()
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "rollouts/"+name+"/stream.jsonl")}}
	s := New(nil, "gpt-6.2-sol")
	s.home = "testdata/rollouts/" + name
	s.sb = f
	r, err := s.Turn(context.Background(), "1", "go")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Notes, isRolloutNote) {
		t.Fatalf("notes %q", r.Notes)
	}
	return r
}

func TestRolloutSearchBatches(t *testing.T) {
	r := rolloutTurn(t, "storefront")
	ss := r.Events.Searches
	if len(ss) != 2 || len(r.Events.Fetches) != 0 {
		t.Fatalf("%d searches, %d fetches", len(ss), len(r.Events.Fetches))
	}
	want := []string{"Acme Print API paperback shipping webhooks sandbox print on demand docs",
		"Shelfprint API custom storefront paperback print and ship", "Pagecraft book API paperback print fulfillment"}
	if !reflect.DeepEqual(ss[0].Queries, want) || ss[0].Query != strings.Join(want, "\n") || strings.Contains(ss[0].Query, "...") {
		t.Fatalf("queries %q / %q", ss[0].Queries, ss[0].Query)
	}
	s := ss[0]
	if len(s.Results) < 10 || s.Results[0] != "https://help.acmeprint.example/articles/1001-can-i-create-a-print-job-from-an-acme-project" ||
		s.Hits[0].Title != "Can I Create a Print Job From an Acme Project? | Acme Developer Portal" ||
		!strings.Contains(s.Hits[0].Excerpt, "served from a public URL") || len(s.Hits[0].Excerpt) > excerptCap {
		t.Fatalf("results %v, first hit %+v", s.Results, s.Hits[0])
	}
	if !contains(s.Domains, "developers.acmeprint.example") || !contains(s.Domains, "shelfprint.example") {
		t.Fatalf("domains %v", s.Domains)
	}
	// The stream's times stay: the rollout replaced its events, it didn't add to them.
	if ss[0].At <= 0 || ss[1].At < ss[0].At {
		t.Fatalf("at %v %v", ss[0].At, ss[1].At)
	}
}

func TestRolloutFindsAreReads(t *testing.T) {
	r := rolloutTurn(t, "extract")
	if len(r.Events.Searches) != 1 || len(r.Events.Searches[0].Results) == 0 {
		t.Fatalf("searches %+v", r.Events.Searches)
	}
	fs := r.Events.Fetches
	if len(fs) != 2 {
		t.Fatalf("fetches %+v", fs)
	}
	for _, f := range fs {
		if !strings.HasPrefix(f.URL, "https://docs.acme.example/") || f.Status != 200 || f.Note != "" {
			t.Errorf("fetch %+v", f)
		}
	}
	if fs[0].URL == fs[1].URL {
		t.Errorf("both finds read %s", fs[0].URL)
	}
}

func TestRolloutOpensByReference(t *testing.T) {
	r := rolloutTurn(t, "author-site")
	if len(r.Events.Searches) != 3 {
		t.Fatalf("searches %d", len(r.Events.Searches))
	}
	var got []string
	for _, f := range r.Events.Fetches {
		got = append(got, f.URL)
	}
	want := []string{"https://help.acmeprint.example/articles/2014-how-does-acme-direct-merchant-pricing-work",
		"https://shelfprint.example/help/which-websites-can-i-connect"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("opened %q", got)
	}
	if n := len(r.Events.Searches[1].Queries); n != 3 {
		t.Fatalf("second batch: %d queries", n)
	}
}

// Without the rollout, the stream's events stand, a find in a page it doesn't name included: a
// read with an empty URL and a note, never dropped.
func TestStreamFindWithoutURLIsKept(t *testing.T) {
	res, err := Parse(fixture(t, "rollouts/extract/stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Events.Fetches) != 1 || res.Events.Fetches[0].URL != "" || !strings.Contains(res.Events.Fetches[0].Note, `"output.value"`) {
		t.Fatalf("fetches %+v", res.Events.Fetches)
	}
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "rollouts/extract/stream.jsonl")}}
	s := New(nil, "gpt-6.2-sol")
	s.home = t.TempDir()
	s.sb = f
	r, _ := s.Turn(context.Background(), "1", "go")
	if len(r.Events.Fetches) != 1 || len(r.Events.Searches) != 1 || !rolloutNoted(r, "no Codex session file") {
		t.Fatalf("%d fetches, %d searches, notes %q", len(r.Events.Fetches), len(r.Events.Searches), r.Notes)
	}
}

// A resumed thread's rollout holds its earlier turns: a turn's events are its own, and a find in a
// page an earlier turn found resolves through the refs kept across turns. One that can't resolve
// is a read with an empty URL and a note.
func TestRolloutTurnsAndRefsAcrossTurns(t *testing.T) {
	b := fixture(t, "rollouts/extract/sessions/2026/12/04/rollout-2026-12-04T17-07-42-01a24206-a6ab-7000-9000-00000000000c.jsonl")
	lines := strings.SplitAfter(string(b), "\n")
	cut := 0 // the first line of the find's call
	for i, l := range lines {
		if strings.Contains(l, `"custom_tool_call"`) && strings.Contains(l, "find:[") {
			cut = i
			break
		}
	}
	if cut == 0 {
		t.Fatal("no find call in the fixture")
	}
	turn1 := strings.Join(lines[:cut], "")
	// The second turn: the find, without its output (Codex's find came back empty), after a
	// task_started of its own.
	turn2 := `{"timestamp":"2026-12-04T17:09:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t2"}}` + "\n"
	for _, l := range lines[cut:] {
		if !strings.Contains(l, `"custom_tool_call_output"`) {
			turn2 += l
		}
	}
	s := New(nil, "")
	refs, seen := s.refs, s.seenTurns
	tr1 := turn{}
	enrichWeb(&tr1, rolloutWeb([]byte(turn1), seen), refs)
	if len(tr1.Events.Searches) != 1 {
		t.Fatalf("turn 1: %d searches", len(tr1.Events.Searches))
	}
	tr2 := turn{}
	enrichWeb(&tr2, rolloutWeb([]byte(turn1+turn2), seen), refs)
	if len(tr2.Events.Searches) != 0 {
		t.Fatalf("turn 2 counted turn 1's search again: %+v", tr2.Events.Searches)
	}
	if len(tr2.Events.Fetches) != 2 {
		t.Fatalf("turn 2 fetches %+v", tr2.Events.Fetches)
	}
	for _, f := range tr2.Events.Fetches {
		if !strings.HasPrefix(f.URL, "https://docs.acme.example/") || f.Note == "" {
			t.Errorf("fetch %+v", f)
		}
	}
	// A fresh session doesn't know turn 1's refs.
	tr3 := turn{}
	enrichWeb(&tr3, rolloutWeb([]byte(turn2), map[string]bool{}), map[string]string{})
	if len(tr3.Events.Fetches) != 2 || tr3.Events.Fetches[0].URL != "" || !strings.Contains(tr3.Events.Fetches[0].Note, "couldn't resolve") {
		t.Fatalf("unresolved %+v", tr3.Events.Fetches)
	}
}

// Through Rollouts the sessions folder is copied out, read, and the copy removed.
func TestRolloutsCopyIsRemoved(t *testing.T) {
	var host, asked string
	cp := func(_ context.Context, p, h string) error {
		asked, host = p, h
		return os.CopyFS(h, os.DirFS("testdata/rollouts/storefront/sessions"))
	}
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "rollouts/storefront/stream.jsonl")}}
	s := New(nil, "")
	s.Rollouts(cp, "/home/agent")
	s.sb = f
	r, err := s.Turn(context.Background(), "1", "go")
	if err != nil {
		t.Fatal(err)
	}
	if asked != "/home/agent/.codex/sessions" || r.Model != "gpt-6.2-sol" || len(r.Events.Searches[0].Results) == 0 {
		t.Fatalf("asked %q, model %q, results %v", asked, r.Model, r.Events.Searches[0].Results)
	}
	if _, err := os.Stat(filepath.Dir(host)); !os.IsNotExist(err) {
		t.Errorf("the copy is still there: %v", err)
	}
	// A copy that fails: the stream's events, and a note.
	f = &fakeSandbox{t: t, turns: [][]byte{fixture(t, "rollouts/storefront/stream.jsonl")}}
	s = New(nil, "")
	s.Rollouts(func(context.Context, string, string) error { return errors.New("gone") }, "/home/agent")
	s.sb = f
	r, _ = s.Turn(context.Background(), "1", "go")
	if len(r.Events.Searches) != 2 || len(r.Events.Searches[0].Results) != 0 || !rolloutNoted(r, "gone") {
		t.Fatalf("searches %+v notes %q", r.Events.Searches, r.Notes)
	}
}

func TestWebRunsReadsObjectLiterals(t *testing.T) {
	js := `text(await tools.web__run({find:[{ref_id:"turn0search0",pattern:"Fee \"x\""}],search_query:[{q:"a"},{"q":"b, {c}"}],open:[{url:"https://x.test/a"}]}))`
	got := webRuns(js)
	want := []webRun{{queries: []string{"a", "b, {c}"}, opens: []webTarget{{url: "https://x.test/a"}},
		finds: []webTarget{{refID: "turn0search0", pattern: `Fee "x"`}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

// Overlapping calls: an item made after a later call opened goes to the call whose code sent its
// queries.
func TestRolloutItemsFindTheirCall(t *testing.T) {
	ts := func(s string) string { return `{"timestamp":"2026-12-04T10:00:0` + s + `.000Z",` }
	b := ts("0") + `"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
` + ts("1") + `"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"tools.web__run({search_query:[{q:\"alpha\"}]})"}}
` + ts("2") + `"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c2","name":"exec","input":"tools.web__run({search_query:[{q:\"beta\"}]})"}}
` + ts("3") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-a","action":{"type":"search","query":"alpha"}}}}
` + ts("4") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-b","action":{"type":"search","query":"beta"}}}}
`
	calls := rolloutWeb([]byte(b), map[string]bool{})
	if len(calls) != 2 || len(calls[0].items) != 1 || calls[0].items[0].id != "exec-a" || len(calls[1].items) != 1 || calls[1].items[0].id != "exec-b" {
		t.Fatalf("calls %+v", calls)
	}
}

// Two open calls that sent the same query: the item goes to the earlier, every time.
func TestRolloutItemOwnerIsDeterministic(t *testing.T) {
	calls := []webCall{{runs: []webRun{{queries: []string{"q"}}}}, {runs: []webRun{{queries: []string{"q"}}}}, {}}
	open := map[string]int{"c1": 0, "c2": 1, "c3": 2}
	for i := 0; i < 50; i++ {
		if got := owner(calls, open, 2, extItem{search: true, queries: []string{"q"}}); got != 0 {
			t.Fatalf("owner %d", got)
		}
	}
}

// The fixtures below are streams and rollouts trimmed to the lines sax reads: Paywise pick and
// build runs (searches in batches of two or three queries, opens and finds by URL, outputs wrapped
// in JSON.stringify and Promise.allSettled) and Mailbolt build and pick runs (opens by a reference
// that is the page's URL, two to four in one call).

// A page opened by a reference that is its URL is that page, however many one call opens (the
// Mailbolt runs' streams record each of two or four opens with an empty URL); a header naming a
// rewritten summary still names the page.
func TestRolloutRefsThatAreURLs(t *testing.T) {
	urls := func(r harness.TurnResult) []string {
		var out []string
		for _, f := range r.Events.Fetches {
			out = append(out, f.URL)
		}
		return out
	}
	// Two opens whose output the model never printed: the pages, with a note, never "".
	r := rolloutTurn(t, "mailbolt-status")
	if got := urls(r); !reflect.DeepEqual(got, []string{"https://mailbolt.example/docs/api-reference/emails/send-email",
		"https://mailbolt.example/docs/api-reference/emails/retrieve-email"}) {
		t.Fatalf("mailbolt-status: %q", got)
	}
	for _, f := range r.Events.Fetches {
		if f.Note == "" || strings.Contains(f.Note, "couldn't resolve") {
			t.Errorf("note %q", f.Note)
		}
	}
	// The stream's item saw the first open complete: its status stays; the second's is unknown.
	if fs := r.Events.Fetches; fs[0].Status != 200 || fs[1].Status != 0 {
		t.Errorf("statuses %d %d", fs[0].Status, fs[1].Status)
	}
	// Three opens and a find in one call, the output JSON.stringify'd.
	r = rolloutTurn(t, "mailbolt-pick-0")
	if got := urls(r); !reflect.DeepEqual(got, []string{"https://mailbolt.example/docs/send-with-nodejs",
		"https://postbox.example/developer/integration/official-libraries", "https://postbox.example/pricing", "https://mailbolt.example/pricing"}) {
		t.Fatalf("mailbolt-pick-0: %q", got)
	}
	if f := r.Events.Fetches[0]; f.Title != "Sending from Node.js - Mailbolt" || f.Status != 200 || f.Note != "" {
		t.Errorf("first page %+v", f)
	}
	// Paywise's pick: opens and finds by URL, two headers "(URL ; rewritten summary of URL)".
	r = rolloutTurn(t, "paywise-pick-0")
	if got := urls(r); !reflect.DeepEqual(got, []string{"https://paywise.example/pricing", "https://docs.paywise.example/checkout/fulfillment",
		"https://paywise.example/us/pricing", "https://docs.paywise.example/checkout/fulfillment.md?ui=full-page"}) {
		t.Fatalf("paywise-pick-0: %q", got)
	}
	if f := r.Events.Fetches[0]; f.Title != "Pricing | Paywise" || f.Note != "" {
		t.Errorf("pricing %+v", f)
	}
}

// Output the model wrapped (JSON.stringify, Promise.allSettled, text(r) of an array) still yields
// its results and pages: reading them as plain text loses every result.
func TestRolloutWrappedOutput(t *testing.T) {
	results := func(r harness.TurnResult) []int {
		var out []int
		for _, s := range r.Events.Searches {
			out = append(out, len(s.Results))
		}
		return out
	}
	for _, c := range []struct {
		name string
		want []int
	}{
		{"paywise-webhook", []int{10}},      // Promise.allSettled([web__run, exec_command]); text(r)
		{"paywise-saas-1", []int{16, 1, 2}}, // two JSON.stringify(r).slice(…)
		{"paywise-pick-1", []int{15, 18, 11}},
		{"mailbolt-welcome-2", []int{14}}, // allSettled, the command's output first
	} {
		r := rolloutTurn(t, c.name)
		got := results(r)
		if len(got) != len(c.want) {
			t.Fatalf("%s: results %v, want %v", c.name, got, c.want)
		}
		for i := range got {
			if (got[i] == 0) != (c.want[i] == 0) || c.want[i] > 0 && got[i] < c.want[i]/2 {
				t.Errorf("%s: results %v, want about %v", c.name, got, c.want)
			}
		}
		for _, s := range r.Events.Searches {
			for _, h := range s.Hits {
				if strings.HasPrefix(h.Title, `"`) || strings.Contains(h.Title, `"value"`) || strings.Contains(h.URL, `\`) {
					t.Errorf("%s: hit %q %q", c.name, h.Title, h.URL)
				}
			}
		}
	}
	// paywise-saas-1's second batch is three queries whose results came back stringified.
	if s := rolloutTurn(t, "paywise-saas-1").Events.Searches[1]; len(s.Queries) != 3 || s.Results[0] != "https://developer.coinpost.example/docs/guides/recurring-billing/create/node/" {
		t.Errorf("second search %q %v", s.Queries, s.Results)
	}
	// Two opens through allSettled(...).then(r => r.forEach(x => text(x))): both pages, titled.
	r := rolloutTurn(t, "mailbolt-welcome")
	if len(r.Events.Fetches) != 2 || r.Events.Fetches[0].Title != "Send an email - Mailbolt" ||
		r.Events.Fetches[1].URL != "https://mailbolt.example/docs/knowledge-base/403-error-mailbolt-dev-domain" || r.Events.Fetches[1].Status != 200 {
		t.Fatalf("fetches %+v", r.Events.Fetches)
	}
}

// Several finds in one page are one read of it, the stream's item for a repeated find included.
func TestRolloutFindsInOnePageAreOneRead(t *testing.T) {
	ts := func(s string) string { return `{"timestamp":"2026-12-04T10:00:0` + s + `.000Z",` }
	view := func(n int, src string) string {
		return `Fees (https://x.test/fees)\nciteturn0view` + strconv.Itoa(n) + ` Source: ` + src + `; Total lines: 9\nL1: fee\n` +
			`--------------------------------------------------------------------------------\n`
	}
	out := view(0, `open({\"ref_id\":\"https://x.test/fees\"})`) + view(1, `find({\"ref_id\":\"https://x.test/fees\",\"pattern\":\"a\"})`) +
		view(2, `find({\"ref_id\":\"https://x.test/fees\",\"pattern\":\"b\"})`) +
		strings.Replace(view(3, `find({\"ref_id\":\"https://x.test/fees/#top\",\"pattern\":\"c\"})`), "(https://x.test/fees)", "(https://x.test/fees/#top)", 1)
	b := ts("0") + `"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
` + ts("1") + `"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"text(await tools.web__run({open:[{ref_id:\"https://x.test/fees\"}],find:[{ref_id:\"https://x.test/fees\",pattern:\"a\"},{ref_id:\"https://x.test/fees\",pattern:\"b\"},{ref_id:\"https://x.test/fees/#top\",pattern:\"c\"}]}))"}}
` + ts("2") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-o","action":{"type":"openPage","url":"https://x.test/fees"}}}}
` + ts("3") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-f","action":{"type":"findInPage","url":"https://x.test/fees","pattern":"a"}}}}
` + ts("4") + `"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"` + out + `"}]}}
`
	tr := turn{web: []webRef{{id: "exec-o", fetch: true, index: 0}, {id: "exec-f", fetch: true, index: 1}}}
	tr.Events.Fetches = []rec.Fetch{{URL: "https://x.test/fees", Status: 200}, {URL: "https://x.test/fees", Status: 200}}
	enrichWeb(&tr, rolloutWeb([]byte(b), map[string]bool{}), map[string]string{})
	if len(tr.Events.Fetches) != 1 || tr.Events.Fetches[0].URL != "https://x.test/fees" || tr.Events.Fetches[0].Title != "Fees" {
		t.Fatalf("fetches %+v", tr.Events.Fetches)
	}
}

// Several web__run calls in one code-mode call: refs number runs across the session, so a run
// that returned nothing leaves a gap; each search's hits are its own run's, never the next
// run's under the first run's query.
func TestWebRunsPairWithTheirOwnBlocks(t *testing.T) {
	hit := func(n, m int, u string) block {
		return block{ref: "turn" + strconv.Itoa(n) + "search" + strconv.Itoa(m), n: n, url: u, title: u}
	}
	searches := func(c webCall) [][2]string {
		var out [][2]string
		for _, e := range c.events(map[string]string{}) {
			if e.search != nil {
				out = append(out, [2]string{e.search.Query, strings.Join(e.search.Results, " ")})
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		call webCall
		want [][2]string
	}{
		// An open-only run (N 4, nothing back), then a search (N 5).
		"open then search": {webCall{runs: []webRun{{opens: []webTarget{{url: "https://x.test/a"}}}, {queries: []string{"docs"}}},
			blocks: []block{hit(5, 0, "https://x.test/1"), hit(5, 1, "https://x.test/2")}},
			[][2]string{{"docs", "https://x.test/1 https://x.test/2"}}},
		// Every run with results: Ns 7 to 9 are runs 0 to 2.
		"three runs, all with results": {webCall{runs: []webRun{{queries: []string{"a"}}, {queries: []string{"b"}}, {queries: []string{"c"}}},
			blocks: []block{hit(7, 0, "https://x.test/a"), hit(8, 0, "https://x.test/b"), hit(9, 0, "https://x.test/c")}},
			[][2]string{{"a", "https://x.test/a"}, {"b", "https://x.test/b"}, {"c", "https://x.test/c"}}},
		"a search between opens": {webCall{runs: []webRun{{opens: []webTarget{{url: "https://x.test/o"}}}, {queries: []string{"q"}}, {opens: []webTarget{{url: "https://x.test/p"}}}},
			blocks: []block{hit(1, 0, "https://x.test/r")}},
			[][2]string{{"q", "https://x.test/r"}}},
	} {
		if got := searches(c.call); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A code-mode call's queries and targets are read whatever quotes the model wrote them in: double,
// single, or a backtick template with no ${…}.
func TestWebRunsQuoteStyles(t *testing.T) {
	js := `await web__run({search_query: [{q: "double \"q\""}, {q: 'single \'q\''}, {q: ` + "`tick q`" + `}, {q: ` + "`skip ${x}`" + `}],
		open: [{ref_id: 'turn0search1'}, {url: ` + "`https://a.test/x`" + `}]})`
	runs := webRuns(js)
	if len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
	if got := strings.Join(runs[0].queries, "|"); got != `double "q"|single 'q'|tick q` {
		t.Errorf("queries %q", got)
	}
	if len(runs[0].opens) != 2 || runs[0].opens[0].refID != "turn0search1" || runs[0].opens[1].url != "https://a.test/x" {
		t.Errorf("opens %+v", runs[0].opens)
	}
}
