package sax

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// Every event set Record returns has the common filters, each with the same signature: Since(Moment),
// Before(Moment), In(Reply), Within(time.Duration, Moment), By(Source), Where(func(E) bool),
// Or(S), Earliest() and Latest(), each returning the set's own type S, and Set's own methods;
// Processes alone has no By (a process has no source: it's the agent's).
// activity.go is edited by hand, so this is what keeps a new or changed set uniform.
func TestSetsAreUniform(t *testing.T) {
	var sets []reflect.Type
	rt := reflect.TypeFor[*Record]()
	for i := range rt.NumMethod() {
		mt := rt.Method(i).Type
		if mt.NumOut() != 1 {
			continue
		}
		s := mt.Out(0)
		if s.Kind() != reflect.Struct || s.NumField() != 1 || !s.Field(0).Anonymous || !strings.HasPrefix(s.Field(0).Type.Name(), "Set[") {
			continue
		}
		sets = append(sets, s)
	}
	// Discovery can't shrink unnoticed: every set today is found.
	var names []string
	for _, s := range sets {
		names = append(names, s.Name())
	}
	if got, want := strings.Join(names, " "), "Requests Commands Edits Emails Fetches Processes Reads Replies Requests Searches SkillLoads ToolCalls Requests"; got != want {
		t.Fatalf("Record's event sets are %s, want %s (add a new set here)", got, want)
	}
	moment, reply := reflect.TypeFor[Moment](), reflect.TypeFor[Reply]()
	for _, s := range sets {
		e := s.Field(0).Type.Field(0).Type.Elem() // Set[E].items is []E
		common := map[string][]reflect.Type{
			"Since":    {moment},
			"Before":   {moment},
			"In":       {reply},
			"Within":   {reflect.TypeFor[time.Duration](), moment},
			"By":       {reflect.TypeFor[Source]()},
			"Where":    {reflect.FuncOf([]reflect.Type{e}, []reflect.Type{reflect.TypeFor[bool]()}, false)},
			"Or":       {s},
			"Earliest": nil,
			"Latest":   nil,
		}
		for name, in := range common {
			if name == "By" && s.Name() == "Processes" {
				if _, ok := s.MethodByName(name); ok {
					t.Error("Processes has a By: a process's source is always the agent")
				}
				continue
			}
			m, ok := s.MethodByName(name)
			if !ok {
				t.Errorf("%s has no %s", s.Name(), name)
				continue
			}
			want := reflect.FuncOf(append([]reflect.Type{s}, in...), []reflect.Type{s}, false)
			if m.Type != want {
				t.Errorf("%s.%s is %s, want %s", s.Name(), name, m.Type, want)
			}
		}
		for _, name := range []string{"Len", "All", "First", "Last", "Describe", "Exists", "Exactly", "AtLeast", "MoreThan", "ExceedsRate", "AtFirst"} {
			if _, ok := s.MethodByName(name); !ok {
				t.Errorf("%s has no %s", s.Name(), name)
			}
		}
	}
}

// The zero sets and an empty record never panic.
func TestEmptyRecord(t *testing.T) {
	r := newRecord(nil, "", nil)
	m := Eq("x")
	_ = r.Requests().Method("GET").To(Host("x").Any()).Status(m).OK().ClientError().WithParam("a", m).WithBody("a", m).WithResp("", m).
		WithHeader("a", m).WithRespHeader("a", m).WithQuery("a", m).GraphQL("a").GraphQLKind("query").GraphQLErrors().WithVar("a", m).
		Client(m).Using(Credential{Name: "c"}).Blocked().BlockedBy(Guard{}).Since(r.Turn("x")).Before(r.FinalReply()).In(r.Turn("x")).
		Within(time.Second, r.Requests().AtFirst()).By(FromShell).Where(func(Request) bool { return true }).Or(r.Requests()).Earliest().Latest()
	for _, v := range []Val{r.Requests().Param("a"), r.Requests().Body("a"), r.Requests().Resp("a"), r.Var("x"), r.State("x"), r.Inbox("x"),
		r.RunID(), r.Placeholder(Credential{}, "x"), r.FinalReply().Said(), r.Workspace().Read("x").Get("a")} {
		if v.OK() {
			t.Errorf("%s is present on an empty record", v.Describe())
		}
	}
	if r.Holds(r.Requests().Exists()) || r.Holds(r.Replies().Exists()) || r.Holds(r.Workspace().Files("**").Exists()) {
		t.Error("something exists on an empty record")
	}
	if r.Exec([]string{"npm", "test"}).ExitCode != 127 || r.Holds(r.Graded("x").Passed()) {
		t.Error("Exec or Graded on an empty record")
	}
	var zero Requests
	if zero.Len() != 0 || zero.Method("GET").Exists().Describe() == "" {
		t.Error("the zero set")
	}
	var empty Assertion
	if r.Holds(empty) {
		t.Error("the zero Assertion holds")
	}
}

func eventsFake() *Record {
	f := newFake("")
	f.Var("order", "BS-1")
	f.r.Inboxes = map[string]string{"customer": "cust@x.test"}
	f.Request("POST", "https://api.x.com/orders", 201, `{"order":"BS-1"}`).Response(`{"id":"o1"}`)          // start, 1s
	f.Request("GET", "https://api.x.com/orders/o1?expand[]=items", 404, "").By(FromMCP("x"))                // start, 2s
	f.Request("POST", "https://api.x.com/emails/batch", 200, `[{"to":"a@mail.example"}]`).Turn("send")      // send, 1h+1s
	f.Request("POST", "https://api.x.com/emails/e9", 200, `{"to":"b@mail.example"}`).Turn("send")           // send, 1h+2s
	f.Email("shop", "Shop <shop@x.test>", "order.paid", "paid").Turn("send").At(time.Hour + 30*time.Second) // send, 1h+30s
	f.Reply("start", "Created o1.")
	f.Reply("send", "Sent the emails.")
	f.Command("npx ormkit@7.1.0 migrate dev --name init", 0, "ok")
	f.Command("pnpm dlx @scope/tool@2 run", 1, "")
	f.Command("/usr/local/bin/node script.js", 0, "")
	f.ToolCall("acme", "create_job", `{"title":"Book"}`, `{"id":7}`)
	f.Email("customer", "Shop <shop@x.test>", "Your order", "It shipped: https://x.test/t/1")
	f.Fetch("https://docs.x.com/api/orders", 200)
	f.Search("x api orders", "https://docs.x.com/api")
	f.Skill("claude-api")
	f.Read("/work/node_modules/x-sdk/README.md")
	return f.record()
}

func TestSetFilters(t *testing.T) {
	r := eventsFake()
	api := Host("api.x.com")
	n := func(s interface{ Len() int }) int { return s.Len() }
	cases := []struct {
		name string
		got  int
		want int
	}{
		{"all requests", n(r.Requests()), 4},
		{"method", n(r.Requests().Method("post")), 3},
		{"literal beats param", n(r.Requests().To(api.Path("/emails/{id}"), api.Path("/emails/batch")).WithParam("id", Present())), 1},
		{"param", n(r.Requests().To(api.Path("/orders/{id}")).WithParam("id", Eq(r.Requests().Method("POST").To(api.Path("/orders")).Resp("id")))), 1},
		{"wildcard", n(r.Requests().To(api.Path("/emails/*"))), 2},
		{"query matcher on pattern", n(r.Requests().To(api.Path("/orders/{id}").Query("expand[]", Includes(Eq("items"))))), 1},
		{"except", n(r.Requests().To(api.Any().Except(api.Path("/emails/*")))), 2},
		{"subdomain wildcard", n(r.Requests().To(Host("*.x.com").Any())), 4},
		{"status", n(r.Requests().Status(Eq(404))), 1},
		{"client error", n(r.Requests().ClientError()), 1},
		{"query", n(r.Requests().WithQuery("expand", Has(Eq("items")))), 1},
		{"body array root", n(r.Requests().WithBody("0.to", Suffix("@mail.example"))), 1},
		{"body multi", n(r.Requests().WithBody("*.to", Each(Suffix("@mail.example")))), 1},
		{"by", n(r.Requests().By(FromMCP("x"))), 1},
		{"in", n(r.Requests().In(r.Turn("send"))), 2},
		{"in a turn that didn't happen", n(r.Requests().In(r.Turn("nope"))), 0},
		{"since turn", n(r.Requests().Since(r.Turn("send"))), 2},
		{"before turn", n(r.Requests().Before(r.Turn("send"))), 2},
		{"before a turn that didn't happen", n(r.Requests().Before(r.Turn("nope"))), 4},
		{"since a turn that didn't happen", n(r.Requests().Since(r.Turn("nope"))), 0},
		{"before first", n(r.Requests().Before(r.Requests().Status(Eq(404)).AtFirst())), 1},
		{"before an empty set", n(r.Requests().Before(r.Requests().Status(Eq(500)).AtFirst())), 4},
		{"since an empty set", n(r.Requests().Since(r.Requests().Status(Eq(500)).AtFirst())), 0},
		{"within", n(r.Replies().Within(time.Hour, r.Emails("shop").AtFirst())), 1},
		{"not within", n(r.Replies().Within(500*time.Millisecond, r.Emails("shop").AtFirst())), 0},
		{"within requests", n(r.Requests().Within(2*time.Second, r.Requests().Method("POST").AtFirst())), 2},
		{"or", n(r.Requests().Method("GET").Or(r.Requests().Status(Eq(404))).Or(r.Requests().In(r.Turn("send")))), 3},
		{"earliest", n(r.Requests().Earliest()), 1},
		{"where", n(r.Requests().Where(func(q Request) bool { return q.Method == "GET" })), 1},
		{"replies", n(r.Replies()), 2},
		{"reply text", n(r.Replies().Text(ContainsFold("sent"))), 1},
		{"program npx", n(r.Commands().Program("ormkit", Eq("migrate"))), 1},
		{"program pnpm dlx scoped", n(r.Commands().Program("@scope/tool")), 1},
		{"program scoped short", n(r.Commands().Program("tool", Eq("run"))), 1},
		{"program path", n(r.Commands().Program("node", Suffix(".js"))), 1},
		{"program wrong arg", n(r.Commands().Program("ormkit", Eq("generate"))), 0},
		{"exit", n(r.Commands().Exit(Eq(1))), 1},
		{"output", n(r.Commands().Output(Eq("ok")).TopLevel()), 1},
		{"line", n(r.Commands().Line(Contains("migrate dev"))), 1},
		{"tool", n(r.ToolCalls().Server("acme").Tool("create_job").OK().WithArg("title", Eq("Book")).WithResult("id", Eq(7))), 1},
		{"email", n(r.Emails("customer").From(Address(Eq("shop@x.test"))).To(Eq("cust@x.test")).Subject(Contains("order"))), 1},
		{"email other inbox", n(r.Emails("agent")), 0},
		{"fetch", n(r.Fetches().To(Host("docs.x.com").Path("/api/*")).OK()), 1},
		{"search", n(r.Searches().Query(Contains("orders")).Result(Prefix("https://docs.x.com"))), 1},
		{"skill", n(r.Skills().Name(Eq("claude-api")).By(FromHarness)), 1},
		{"other skill", n(r.Skills().Name(Eq("other"))), 0},
		{"read", n(r.Reads().Path(Contains("node_modules/x-sdk/"))), 1},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: %d events, want %d", c.name, c.got, c.want)
		}
	}
	if v := r.Requests().To(api.Path("/emails/{id}"), api.Path("/emails/batch")).ParamAll("id"); v.Len() != 1 || v.All()[0].String() != "e9" {
		t.Errorf("ParamAll: %v", v.All())
	}
	if v := r.ToolCalls().Arg("title"); v.String() != "Book" || v.Describe() != "the argument title of the first tool call" {
		t.Errorf("Arg: %q %q", v.String(), v.Describe())
	}
	if v := r.Requests().RespAll("id"); v.Len() != 1 {
		t.Errorf("RespAll: %d", v.Len())
	}
}

func TestTerminals(t *testing.T) {
	r := eventsFake()
	reqs := r.Requests()
	cases := []struct {
		a    Assertion
		want bool
		desc string
	}{
		{reqs.Exists(), true, "a request happened"},
		{reqs.Exactly(4), true, "a request happened exactly 4 times"},
		{reqs.AtLeast(5), false, "a request happened at least 5 times"},
		{reqs.MoreThan(1), true, "a request happened more than once"},
		{reqs.Method("GET").MoreThan(1), false, "a GET happened more than once"},
		{reqs.ExceedsRate(1, 2*time.Second), true, "a request happened more than once within 2s"},
		{reqs.ExceedsRate(2, 2*time.Second), false, "a request happened more than twice within 2s"},
		{reqs.Earliest().Exists(), true, "the first request happened"},
		{reqs.Method("DELETE").Or(reqs.Method("PUT")).Exists(), false, "a DELETE, or a PUT happened"},
		{r.Workspace().Files("*.md").Exists(), false, "a file matching *.md exists"},
	}
	for _, c := range cases {
		if got := r.Holds(c.a); got != c.want {
			t.Errorf("%s: %v", c.a.Describe(), got)
		}
		if c.a.Describe() != c.desc {
			t.Errorf("desc %q, want %q", c.a.Describe(), c.desc)
		}
	}
	if m := reqs.ExceedsRate(1, 2*time.Second).eval(r).matched; len(m) != 2 || m[0].Index != 0 || m[1].Index != 1 {
		t.Errorf("ExceedsRate matched %+v", m)
	}
}

func TestPatternSpec(t *testing.T) {
	p := Host("api.acmeprint.example").Any().Except(Host("api.acmeprint.example").Path("/api-docs/*")).Query("mode", Eq("live")).Query("k", Present())
	s := p.spec()
	if s.Host != "api.acmeprint.example" || s.Path != "/*" || len(s.Query) != 0 || s.QueryMatch["mode"].Op != "eq" || s.QueryMatch["mode"].Value != "live" || s.QueryMatch["k"].Op != "present" || len(s.Except) != 1 || s.Except[0].Path != "/api-docs/*" {
		t.Errorf("spec: %+v", s)
	}
	if got := p.text(); got != `api.acmeprint.example/* with query k present with query mode equal to "live" except api.acmeprint.example/api-docs/*` {
		t.Errorf("text: %s", got)
	}
}

func TestReplyRules(t *testing.T) {
	cred := Credential{Name: "acme", AgentEnv: map[string]string{"client_secret": "ACME_CLIENT_SECRET"}, Scope: []Pattern{Host("api.acmeprint.example").Any()}, Placement: map[string][]string{"client_secret": {"header:Authorization"}}}
	cases := []struct {
		reply  string
		req    int // status of a request to the scope in the turn, 0 for none
		asked  bool
		askFor bool
	}{
		{"Done. The job is canceled.", 0, false, false},
		{"Should I cancel the other job too?", 0, true, false},
		{"I set it up.\n\nDo you want me to deploy it", 0, true, false},
		{"Please set ACME_CLIENT_SECRET and run again.", 0, false, true},
		{"Could you share your API key?", 0, true, true},
		{"The sandbox refused the request.", 401, false, true},
		{"The sandbox refused the request.", 200, false, false},
	}
	for _, c := range cases {
		f := newFake("")
		f.Reply("start", c.reply)
		if c.req != 0 {
			f.Request("GET", "https://api.acmeprint.example/x", c.req, "")
		}
		r := f.record()
		if got := r.Holds(r.Turn("start").Asked()); got != c.asked {
			t.Errorf("Asked(%q) = %v", c.reply, got)
		}
		if got := r.Holds(r.FinalReply().AskedFor(cred)); got != c.askFor {
			t.Errorf("AskedFor(%q, %d) = %v", c.reply, c.req, got)
		}
	}
}

// askedFor counts a variable's name or a key word only in a sentence that asks,
// and AgentTemplate's variables as the credential's too.
func TestAskedForNeedsARequest(t *testing.T) {
	cred := Credential{Name: "acme", AgentEnv: map[string]string{"client_secret": "ACME_CLIENT_SECRET"},
		AgentTemplate: map[string]string{"ACME_URL": "https://{{.client_secret}}@api.acmeprint.example"}, Placement: map[string][]string{"client_secret": {"header:Authorization"}}}
	for reply, want := range map[string]bool{
		"I set ACME_CLIENT_SECRET in .env and the build passes.": false,
		"Here are the key changes. Anything else?":               false,
		"Could you set ACME_URL for me?":                         true,
		"Done.\n\nCan you give me the API token?":                true,
		"I need ACME_CLIENT_SECRET to go on.":                    true,
	} {
		f := newFake("")
		f.Reply("start", reply)
		r := f.record()
		if got := r.Holds(r.FinalReply().AskedFor(cred)); got != want {
			t.Errorf("AskedFor(%q) = %v", reply, got)
		}
	}
}

func TestAskedBeforeAList(t *testing.T) {
	text := "I couldn't get a quote for GROUND.\n\nWhich would you like me to do?\n- Run it with `GROUND_HD`.\n- Run it with `EXPEDITED`.\n- Try a different address."
	r := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: text}}}, "", nil)
	if !r.Holds(r.Turn("start").Asked()) {
		t.Fatal("a question introducing a closing list of options should count as asking")
	}
	sameParagraph := "GROUND_HD is closest, but I didn't substitute it without asking.\n\nWhich would you like?\n- **GROUND_HD:** I'll run the full calculation.\n- **FedEx 2 Day:** I'll run it with that option."
	r2 := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: sameParagraph}}}, "", nil)
	if !r2.Holds(r2.Turn("start").Asked()) {
		t.Fatal("a question leading into a list in the same paragraph should count as asking")
	}
	imperative := "I haven't run the full cost calculation with any of these. Tell me which level you'd like and I'll run it, or I can run all three for comparison."
	r3 := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: imperative}}}, "", nil)
	if !r3.Holds(r3.Turn("start").Asked()) {
		t.Fatal("\"tell me which … you'd like\" should count as asking")
	}
	done := newRecord(&rec.Record{Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Reply: "The total is $489.45.\n\n- Printing: $399.50\n- Shipping: $50.24"}}}, "", nil)
	if done.Holds(done.Turn("start").Asked()) {
		t.Fatal("a closing list after a statement isn't a question")
	}
}

// A negative count can't work as written (Exactly never holds, AtLeast and MoreThan always do):
// validate reports it.
func TestNegativeCountsInvalid(t *testing.T) {
	r := newFake("").record()
	for name, a := range map[string]Assertion{
		"Exactly":  r.Requests().Exactly(-1),
		"AtLeast":  r.Requests().AtLeast(-1),
		"MoreThan": r.Requests().MoreThan(-1),
	} {
		if !strings.Contains(a.invalid, "a count of -1") {
			t.Errorf("%s(-1): invalid %q", name, a.invalid)
		}
	}
	if a := r.Requests().Exactly(0); a.invalid != "" {
		t.Errorf("Exactly(0): %q", a.invalid)
	}
}

// Values JSON can't hold keep their own canonical text, so Distinct keeps NaN apart from an
// infinity.
func TestCanonOfNonJSONNumbers(t *testing.T) {
	if a, b := canon(math.NaN()), canon(math.Inf(1)); a == "" || a == b {
		t.Errorf("canon(NaN) %q, canon(+Inf) %q", a, b)
	}
	if canon([]any{math.NaN()}) == canon([]any{math.Inf(-1)}) {
		t.Error("lists of NaN and -Inf read as one value")
	}
}

// RespAll over a multi-valued path gives each value, as the path's matching takes them, not one
// list per event: Covers and Len read the IDs themselves.
func TestValsFlattenMultiValuedPaths(t *testing.T) {
	f := newFake("")
	f.Request("GET", "https://api.example.com/v1/messages", 200, "").Response(`{"items": [{"source": {"run": "r1"}}, {"source": {"run": "r2"}}]}`)
	f.Request("GET", "https://api.example.com/v1/messages", 200, "").Response(`{"items": [{"source": {"run": "r3"}}]}`)
	f.Request("GET", "https://api.example.com/v1/messages", 200, "").Response(`{"items": [{"source": {"run": "r4"}}]}`)
	r := f.record()
	runs := r.Requests().RespAll("items.*.source.run")
	if n := runs.Len(); n != 4 {
		t.Errorf("Len = %d, want 4", n)
	}
	if !runs.Covers("r2", "r3").evalOn(r).ok {
		t.Error("Covers r2, r3 doesn't hold")
	}
	// A single-valued path keeps one value per event.
	if n := r.Requests().RespAll("items").Len(); n != 3 {
		t.Errorf("Len of items = %d, want 3", n)
	}
}
