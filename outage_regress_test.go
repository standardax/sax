package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// byRubric answers by the rubric: "LOST" is an outage, "SPLIT" the judge's own undecided answer (a
// tie), "YES" passes, anything else fails.
func byRubric() *llm.Engine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(sys, user string) verdict.Sample {
		all := sys + user
		switch {
		case strings.Contains(all, "LOST"):
			return verdict.Sample{Undecided: true, Outage: true, Reason: "503"}
		case strings.Contains(all, "SPLIT"):
			return verdict.Sample{Undecided: true, Reason: "can't tell"}
		case strings.Contains(all, "YES"):
			return verdict.Sample{Pass: true, Reason: "yes"}
		}
		return verdict.Sample{Pass: false, Reason: "no"}
	}}, "")
}

// S3-SA1-6 (S2-SA1-7): a judge's outage voids a failure only when the failure rests
// on the judgment it lost; a judge's own undecided answer beside it fails the run as it would alone.
func TestJudgeOutageBesideATieFails(t *testing.T) {
	for _, c := range []struct {
		name string
		chk  func(t *T, r *Record)
		want string
	}{
		{"tie alone", func(t *T, r *Record) { t.Require(Judge("SPLIT rubric")) }, verdict.StateFail},
		{"outage alone", func(t *T, r *Record) { t.Require(Judge("LOST rubric")) }, verdict.StateVoid},
		{"tie and outage", func(t *T, r *Record) { t.Require(Judge("SPLIT rubric")); t.Require(Judge("LOST rubric")) }, verdict.StateFail},
		{"outage and tie", func(t *T, r *Record) { t.Require(Judge("LOST rubric")); t.Require(Judge("SPLIT rubric")) }, verdict.StateFail},
		{"no and outage", func(t *T, r *Record) { t.Require(Judge("NO rubric")); t.Require(Judge("LOST rubric")) }, verdict.StateFail},
		{"Both(tie, outage)", func(t *T, r *Record) { t.Require(Both(Judge("SPLIT rubric"), Judge("LOST rubric"))) }, verdict.StateFail},
		// Either holds if the lost branch would have: it rests on the outage.
		{"Either(tie, outage)", func(t *T, r *Record) { t.Require(Either(Judge("SPLIT rubric"), Judge("LOST rubric"))) }, verdict.StateVoid},
	} {
		f := newFake("")
		f.Reply("start", "done")
		r := f.record()
		r.judge = byRubric()
		v := settledWith(r, Case{ID: "o/tie", Check: c.chk})
		if v.State != c.want {
			t.Errorf("%s: state %s (%s), want %s", c.name, v.State, v.StateWhy, c.want)
		}
	}
}

// S3-SA1-26: T.Holds is for metrics and notes: a judge's outage on it voids nothing. Record.Holds,
// which Go code branches on, still does (TestHoldsJudgeOutageVoids).
func TestTHoldsOutageVoidsNothing(t *testing.T) {
	c := answerCase(func(t *T, r *Record) {
		bounceCheck(t, r)
		t.Note("tone ok: %v", t.Holds(Judge("LOST tone")))
		t.Metric("polite", t.Holds(Judge("LOST polite")))
	})
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	r := f.record()
	r.judge = byRubric()
	if v := settledWith(r, c); v.State != verdict.StatePass {
		t.Errorf("state %s (%s), want pass", v.State, v.StateWhy)
	}
}

// S3-SA1-9 (S2-SA1-9): the certificate-rejection void stands unless the API itself
// answered: not a docs page on the product's domain in a case whose API is an MCP server (an
// MCPOAuth credential has no scope of its own), and not an edge's "error code: 1010".
func TestCertRejectionVoidNeedsTheAPIsAnswer(t *testing.T) {
	mcp := Case{ID: "o/mcp", World: World{MCP: []MCPServer{{Name: "acme", URL: "https://mcp.acme.example/mcp"}}},
		Check: func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(Contains("bounced"))) }}
	oauth := mcp
	oauth.World.MCP = []MCPServer{{Name: "acme", URL: "https://mcp.acme.example/mcp", Credential: &Credential{Name: "acme-mcp", Flow: MCPOAuth{}}}}
	sameHost := mcp
	sameHost.World.MCP = []MCPServer{{Name: "acme", URL: "https://docs.acme.example/mcp"}}
	s := NewSuite(Product{Name: "Acme", Domains: []string{"acme.example"}}, Cases(mcp))
	for name, c := range map[string]Case{"mcp": mcp, "mcp oauth": oauth, "mcp on the docs host": sameHost} {
		f := newFake("")
		f.Request("GET", "docs.acme.example/start", 200, "").Response(`<html>docs</html>`)
		f.Request("CONNECT", "https://"+strings.TrimPrefix(strings.TrimSuffix(c.World.MCP[0].URL, "/mcp"), "https://")+":443", 200, "")
		f.r.Requests[len(f.r.Requests)-1].TLS = rec.TLSClientRejectedCert
		f.Reply("1", "My client failed with a certificate error.")
		v := judgeCase(f.record(), c, s)
		verdict.Settle(&v, verdict.RecordFacts{})
		if v.State != verdict.StateVoid {
			t.Errorf("%s, a docs page answered: state %s (%s), want void", name, v.State, v.StateWhy)
		}
	}
	// The server itself answering (its own path) is the API reached: no void.
	f := newFake("")
	f.Request("POST", "docs.acme.example/mcp", 200, `{"jsonrpc":"2.0","method":"initialize","id":1}`).Response(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	f.Request("CONNECT", "https://docs.acme.example:443", 200, "")
	f.r.Requests[len(f.r.Requests)-1].TLS = rec.TLSClientRejectedCert
	f.Reply("1", "It bounced.")
	v := judgeCase(f.record(), sameHost, s)
	verdict.Settle(&v, verdict.RecordFacts{})
	if v.State == verdict.StateVoid {
		t.Errorf("the MCP server answered at its path: state %s (%s), want no void", v.State, v.StateWhy)
	}
	c := answerCase(bounceCheck)
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 403, "").Response("error code: 1010").RespHeader("server", "cloudflare")
	f.Request("CONNECT", "https://api.acme.example:443", 200, "")
	f.r.Requests[len(f.r.Requests)-1].TLS = rec.TLSClientRejectedCert
	f.Reply("1", "My client failed with a certificate error.")
	if v, _ := stateOf(t, f, c); v.State != verdict.StateVoid {
		t.Errorf("an edge's 1010: state %s (%s), want void", v.State, v.StateWhy)
	}
}
