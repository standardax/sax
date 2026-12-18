package saxcmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
)

// A vendor's own client sent the key twice, in Authorization (swapped) and in a JSON body field
// credential.placement doesn't name (sent as the placeholder), and the API read the body's and
// answered 401. sax never put the key there, so api-calls-succeed reads the endpoint as Not
// settled, naming the field to add to credential.placement, never the vendor's or the agent's
// failure; the run's verdict notes it and fails, as for a call off the key's scope. A 401 whose
// request carried the key only where it was swapped stays an ordinary failure; once the field is
// declared (and swapped), the call reads as it ended.
func TestKeyLeftUnswappedIsNotSettled(t *testing.T) {
	const ph = "dev:quiet-falcon-650|kX3mQ9vL2pR7tW4yZ8bN1cF6hJ0sD5gA"
	call := func(path string, status int, left ...rec.Unswapped) rec.Request {
		return rec.Request{Event: rec.Event{Source: "shell", Turn: "start", At: 1}, Method: "POST", URL: "https://mailkit.example/api/" + path, Status: status,
			Header: map[string][]string{"Authorization": {"Deploy " + ph}}, Body: []byte(`{"adminKey":"` + ph + `"}`),
			RespBody: []byte(`{"code":"MalformedAccessToken"}`), Using: []string{"mailkit"}, Unswapped: left}
	}
	inBody := rec.Unswapped{Credential: "mailkit", Part: "key", Where: "body:adminKey", Why: rec.UnswappedUndeclared}
	r := rec.Record{Placeholders: map[string]string{"mailkit/key": ph}, Requests: []rec.Request{
		call("query", 200),
		call("get_config", 401, inBody),
		call("push", 401),
		// The agent's own mistake in a declared field stays its failure.
		call("schedule", 401, rec.Unswapped{Credential: "mailkit", Part: "key", Where: "body:adminKey", Why: rec.UnswappedPartial}),
	}}
	c := mailkit(t)
	passed, notes, pk := judgeSaved(t, c, r)
	if passed || pk.API == nil || len(pk.API.Unplaced) != 1 || pk.API.Unplaced[0].Endpoint() != "POST /api/get_config" ||
		fmt.Sprint(pk.API.Unplaced[0].Left) != "[{body:adminKey undeclared}]" || len(pk.API.Unresolved) != 2 {
		t.Fatalf("passed %v, api %+v", passed, pk.API)
	}
	if n := strings.Join(notes, "\n"); !strings.Contains(n, `POST /api/get_config on mailkit.example; the key also went in body:adminKey, which the key's placement (header:Authorization) doesn't name`) ||
		!strings.Contains(n, `add "body:adminKey" to credential.placement`) {
		t.Errorf("notes %q", notes)
	}

	// Only the unswapped endpoint: Not settled in the report, with the advice.
	r.Requests = r.Requests[1:2]
	_, _, pk = judgeSaved(t, c, r)
	b := newBuilder(c, modeKeyed)
	b.addProbe(&probe.Report{}, "probe.json")
	b.runs = append(b.runs, run3("keyed/use_send-test-email/codex/0", "codex", "send-test-email", pk))
	b.nByH["codex"]++
	b.addRuns(nil, false)
	got := checkOf(t, b.finish(), checkcatalog.APICallsSucceed)
	if got.Result != resInconclusive || !strings.Contains(got.Detail, `add "body:adminKey" to credential.placement`) {
		t.Errorf("api-calls-succeed: %s: %s", cheque(got), got.Detail)
	}

	// The last call decides: a later 401 whose key was swapped wherever it went is a failure.
	r.Requests = []rec.Request{call("get_config", 401, inBody), call("get_config", 401)}
	r.Requests[1].At = 2
	if _, _, pk = judgeSaved(t, c, r); len(pk.API.Unplaced) != 0 || len(pk.API.Unresolved) != 1 {
		t.Errorf("a later swapped call: %+v", pk.API)
	}
	// A GET confirming the agent's own delete decides nothing: the unswapped GET before it does.
	get := call("items/9", 401, rec.Unswapped{Credential: "mailkit", Part: "key", Where: "query:key", Why: rec.UnswappedUndeclared})
	get.Method = "GET"
	del, gone := call("items/9", 204), call("items/9", 404)
	del.Method, gone.Method = "DELETE", "GET"
	del.At, gone.At = 2, 3
	r.Requests = []rec.Request{get, del, gone}
	if _, _, pk = judgeSaved(t, c, r); len(pk.API.Unplaced) != 1 || pk.API.Unplaced[0].Endpoint() != "GET /api/items/{id}" || len(pk.API.Unresolved) != 0 {
		t.Errorf("a GET confirming a delete: %+v", pk.API)
	}
}

// Each reason the key went out unswapped gets its own advice; a place sax can't swap in (the
// path, a nested body field) isn't offered for credential.placement.
func TestUnplacedText(t *testing.T) {
	pl := []string{"header:Authorization"}
	for _, c := range []struct {
		l    Left
		want string
	}{
		{Left{"query:key", rec.UnswappedUndeclared}, `add "query:key" to credential.placement`},
		{Left{"path", rec.UnswappedUndeclared}, "where sax never swaps it"},
		{Left{"body:auth.key", rec.UnswappedUndeclared}, "where sax never swaps it"},
		{Left{"body:adminKey", rec.UnswappedUnread}, "encoded or too large for sax to read"},
		{Left{"query:key", rec.UnswappedAmbiguous}, "more than one way"},
		{Left{"path", rec.UnswappedWithheld}, "encoded separator"},
	} {
		if got := unplacedText([]Left{c.l}, pl); !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q, want %q", c.l, got, c.want)
		}
	}
}
