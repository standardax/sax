package codex

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// lineSandbox plays one turn's stream a line at a time, each a few milliseconds after the last,
// so the lines' arrival times are in order.
type lineSandbox struct{ lines []string }

func (f *lineSandbox) Exec(_ context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) == 2 && argv[1] == "--version" {
		return sandbox.ExecResult{Stdout: []byte("codex-cli 0.173.0\n")}, nil
	}
	for _, l := range f.lines {
		time.Sleep(3 * time.Millisecond)
		opt.Stdout.Write([]byte(l + "\n"))
	}
	return sandbox.ExecResult{}, nil
}

// webStarted and webDone are a web_search item's start and its completion with action.
func webStarted(id string) string {
	return `{"type":"item.started","item":{"id":"` + id + `","type":"web_search","query":"","action":{"type":"other"}}}`
}

func webDone(id, action string) string {
	return `{"type":"item.completed","item":{"id":"` + id + `","type":"web_search","query":"","action":` + action + `}}`
}

// Web items that complete in the reverse of the order they started are in the order they started,
// whether the rollout can't be read or isn't asked for (a read one: TestRolloutMergeBeforeTimeOrder).
func TestWebEventsInStartOrder(t *testing.T) {
	stream := []string{
		`{"type":"thread.started","thread_id":"0199a213-81c0-7000-8000-000000000009"}`,
		webStarted("ws_a"), webStarted("ws_b"), webStarted("fa"), webStarted("fb"),
		webDone("ws_b", `{"type":"search","query":"beta"}`), webDone("ws_a", `{"type":"search","query":"alpha"}`),
		webDone("fb", `{"type":"open_page","url":"https://b.test/"}`), webDone("fa", `{"type":"open_page","url":"https://a.test/"}`),
		`{"type":"item.completed","item":{"id":"m","type":"agent_message","text":"done"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":2}}`,
	}
	for name, setup := range map[string]func(s *Session){
		"no rollout": func(*Session) {},
		"an unreadable rollout": func(s *Session) {
			s.Rollouts(func(context.Context, string, string) error { return errors.New("gone") }, "/home/agent")
		},
	} {
		s := New(&lineSandbox{lines: stream}, "gpt-5.5")
		setup(s)
		r, err := s.Turn(context.Background(), "1", "go")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		e := r.Events
		if len(e.Searches) != 2 || e.Searches[0].Query != "alpha" || e.Searches[1].Query != "beta" || e.Searches[0].At >= e.Searches[1].At ||
			len(e.Fetches) != 2 || e.Fetches[0].URL != "https://a.test/" || e.Fetches[1].URL != "https://b.test/" || e.Fetches[0].At >= e.Fetches[1].At {
			t.Errorf("%s: searches %+v fetches %+v", name, e.Searches, e.Fetches)
		}
	}
}

// The rollout's merge finds the stream's items by the order they were added, before they're put
// in time order: a read the rollout names takes its item's place and time, and a repeated find in
// a page the turn read goes, whatever order the items completed in.
func TestRolloutMergeBeforeTimeOrder(t *testing.T) {
	p := newParser(nil)
	for i, l := range []string{
		webStarted("other"), webStarted("exec-f"), webStarted("exec-o"),
		webDone("exec-o", `{"type":"open_page","url":"https://x.test/fees"}`),
		webDone("exec-f", `{"type":"find_in_page","url":"https://x.test/fees","pattern":"a"}`),
		webDone("other", `{"type":"open_page","url":"https://y.test/z"}`),
		`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`,
	} {
		p.line(time.Duration(i+1)*time.Second, []byte(l))
	}
	tr, err := p.finish()
	if err != nil {
		t.Fatal(err)
	}
	ts := func(s string) string { return `{"timestamp":"2026-12-04T10:00:0` + s + `.000Z",` }
	view := func(n int, src string) string {
		return "Fees (https://x.test/fees)\\n\ue200cite\ue202turn0view" + strconv.Itoa(n) + "\ue201 Source: " + src + `; Total lines: 9\nL1: fee\n` +
			`--------------------------------------------------------------------------------\n`
	}
	out := view(0, `open({\"ref_id\":\"https://x.test/fees\"})`) + view(1, `find({\"ref_id\":\"https://x.test/fees\",\"pattern\":\"a\"})`)
	b := ts("0") + `"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}
` + ts("1") + `"type":"response_item","payload":{"type":"custom_tool_call","call_id":"c1","name":"exec","input":"text(await tools.web__run({open:[{ref_id:\"https://x.test/fees\"}],find:[{ref_id:\"https://x.test/fees\",pattern:\"a\"}]}))"}}
` + ts("2") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-o","action":{"type":"openPage","url":"https://x.test/fees"}}}}
` + ts("3") + `"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","kind":"web.search","id":"exec-f","action":{"type":"findInPage","url":"https://x.test/fees","pattern":"a"}}}}
` + ts("4") + `"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"` + out + `"}]}}
`
	enrichWeb(&tr, rolloutWeb([]byte(b), map[string]bool{}), map[string]string{})
	sortWeb(&tr.Events)
	f := tr.Events.Fetches
	want := []rec.Fetch{{Event: rec.Event{At: time.Second}, URL: "https://y.test/z"}, {Event: rec.Event{At: 3 * time.Second}, URL: "https://x.test/fees", Title: "Fees"}}
	if len(f) != 2 || f[0].At != want[0].At || f[0].URL != want[0].URL || f[1].At != want[1].At || f[1].URL != want[1].URL || f[1].Title != want[1].Title {
		t.Fatalf("fetches %+v", f)
	}
}
