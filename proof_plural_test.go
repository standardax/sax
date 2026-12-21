package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// S3-SA1-1 (S2-SA1-2, S2-SA1-4): a plural reader (BodyAll, ArgAll) and the
// aggregates over it take its set's class as read on this record: a filter whose operand proves
// nothing here (an empty Count, a value only World.Prepare read) proves nothing through them. (A
// workspace file's text never proves, whatever it's matched against: the File rows pin that.)
func TestPluralReaderProvesLive(t *testing.T) {
	logged := func(r *Record) Requests {
		return r.Requests().To(Host("log.example").Any()).WithBody("n", Eq(acmeAPI(r).RespAll("id").Count()))
	}
	for name, chk := range map[string]func(t *T, r *Record){
		"BodyAll Has":      func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Has(Eq(0))) },
		"BodyAll Each":     func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Each(Eq(0))) },
		"BodyAll Count":    func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Count().Is(Eq(1))) },
		"BodyAll Min":      func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Min().Is(Eq(0))) },
		"BodyAll Max":      func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Max().Is(Eq(0))) },
		"BodyAll Sum":      func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Sum().Is(Eq(0))) },
		"BodyAll Covers":   func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Covers(0)) },
		"BodyAll Distinct": func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Distinct().Has(Eq(0))) },
		"ArgAll Has": func(t *T, r *Record) {
			t.Require(r.ToolCalls().WithArg("n", Eq(acmeAPI(r).RespAll("id").Count())).ArgAll("n").Has(Eq(0)))
		},
		"File Is count": func(t *T, r *Record) {
			t.Require(r.Workspace().Read("out.txt").Is(Eq(acmeAPI(r).RespAll("id").Count())))
		},
	} {
		c := answerCase(chk)
		c.OneOff = true
		f := newFake("")
		f.Request("POST", "log.example/n", 200, `{"n": 0}`)
		f.ToolCall("srv", "t", `{"n": 0}`, `{"text":"ok"}`)
		f.Edit("out.txt", "0")
		f.Reply("1", "0")
		if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
			t.Errorf("%s over an empty count: state %s, proves %v (%s)", name, v.State, proves, v.StateWhy)
		}
	}
	// World.Prepare's value as the filter's operand, read through a plural reader.
	c := answerCase(func(t *T, r *Record) {
		prep := r.Requests().By(FromPrepare).Resp("id")
		t.Require(r.ToolCalls().WithArg("id", Eq(prep)).ArgAll("id").Has(Eq("e-1")))
	})
	c.OneOff = true
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`).By(FromPrepare)
	f.ToolCall("srv", "t", `{"id": "e-1"}`, `{"text":"ok"}`)
	f.Reply("1", "e-1")
	if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
		t.Errorf("ArgAll over Prepare's value: state %s, proves %v (%s)", v.State, proves, v.StateWhy)
	}
	// With the agent's own answer there, the same checks prove.
	for name, chk := range map[string]func(t *T, r *Record){
		"BodyAll Has":   func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Has(Eq(1))) },
		"BodyAll Count": func(t *T, r *Record) { t.Require(logged(r).BodyAll("n").Count().Is(Eq(1))) },
	} {
		c := answerCase(chk)
		c.OneOff = true
		f := newFake("")
		f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`)
		f.Request("POST", "log.example/n", 200, `{"n": 1}`)
		f.Edit("out.txt", "1")
		f.Reply("1", "1")
		if v, _ := stateOf(t, f, c); v.State != verdict.StatePass {
			t.Errorf("%s with the answer: state %s (%s), want pass", name, v.State, v.StateWhy)
		}
	}
}

// S3-SA1-3 (S2-SA1-4): In over values some of which World.Prepare read proves only when the value
// it matched is one the agent's own work read; nested, where which one matched isn't seen, In over
// mixed values proves nothing.
func TestInMixedValuesProveOnTheMatch(t *testing.T) {
	ids := func(r *Record) Vals { return acmeAPI(r).RespAll("id") }
	for _, c := range []struct {
		name  string
		said  string // the reply, the file and the logged id
		check func(t *T, r *Record)
		want  string
	}{
		{"reply, Prepare's", "old", func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(In(ids(r)))) }, verdict.StateNotGraded},
		{"reply, the agent's", "other", func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(In(ids(r)))) }, verdict.StatePass},
		{"file, Prepare's", "old", func(t *T, r *Record) { t.Require(r.Workspace().Read("out.txt").Is(In(ids(r)))) }, verdict.StateNotGraded},
		{"Has, Prepare's", "old", func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).BodyAll("id").Has(In(ids(r))))
		}, verdict.StateNotGraded},
		{"Has, the agent's", "other", func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).BodyAll("id").Has(In(ids(r))))
		}, verdict.StatePass},
		{"Each, Prepare's", "old", func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).BodyAll("id").Each(In(ids(r))))
		}, verdict.StateNotGraded},
		{"Each matcher, Prepare's", "old", func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).Body("ids").Is(Each(In(ids(r)))))
		}, verdict.StateNotGraded},
		{"Each matcher, the agent's", "other", func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).Body("ids").Is(Each(In(ids(r)))))
		}, verdict.StatePass},
		{"nested, Prepare's", "old", func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(AllOf(Present(), In(ids(r))))) }, verdict.StateNotGraded},
		// Nested, which value matched isn't seen: In over mixed values proves nothing (not graded,
		// never a pass on Prepare's value).
		{"nested, the agent's", "other", func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(AllOf(Present(), In(ids(r))))) }, verdict.StateNotGraded},
	} {
		for _, prepFirst := range []bool{true, false} {
			cs := answerCase(c.check)
			cs.OneOff = true
			f := newFake("")
			prep := func() {
				f.Request("GET", "api.acme.example/emails/old", 200, "").Response(`{"id": "old"}`).By(FromPrepare)
			}
			if prepFirst {
				prep()
			}
			f.Request("GET", "api.acme.example/emails/other", 200, "").Response(`{"id": "other"}`)
			if !prepFirst {
				prep()
			}
			f.Request("POST", "log.example/ids", 200, `{"id": "`+c.said+`", "ids": ["`+c.said+`"]}`)
			f.Edit("out.txt", c.said)
			f.Reply("1", c.said)
			if v, _ := stateOf(t, f, cs); v.State != c.want {
				t.Errorf("%s (Prepare first %v): state %s (%s), want %s", c.name, prepFirst, v.State, v.StateWhy, c.want)
			}
		}
	}
}
