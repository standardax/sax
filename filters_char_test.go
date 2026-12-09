package sax

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Characterization of the filters: how each describes itself and what synthesis builds for it.
// The goldens pin today's words and records; the known gaps are the sets whose synthesized
// record doesn't satisfy them, kept here so a fix shows up as a change to the list.

// charCase is an assertion built on a record, so it can be built again on the synthesized one.
type charCase struct {
	name string
	a    func(r *Record) Assertion
}

// metaSet is what every event set's common filters look like, for the generic cases.
type metaSet[S any] interface {
	Since(Moment) S
	Before(Moment) S
	In(Reply) S
	Within(time.Duration, Moment) S
	By(Source) S
	Or(S) S
	Earliest() S
	Latest() S
	Exists() Assertion
}

func metaCases[S metaSet[S]](kind string, base func(r *Record) S, where func(S) S) []charCase {
	c := func(name string, f func(r *Record, s S) S) charCase {
		return charCase{kind + "." + name, func(r *Record) Assertion { return f(r, base(r)).Exists() }}
	}
	return []charCase{
		c("Exists", func(_ *Record, s S) S { return s }),
		c("Since(turn)", func(r *Record, s S) S { return s.Since(r.Turn("cancel")) }),
		c("Since(AtFirst)", func(r *Record, s S) S { return s.Since(r.Emails("hook").AtFirst()) }),
		c("Before(turn)", func(r *Record, s S) S { return s.Before(r.Turn("cancel")) }),
		c("Before(AtFirst)", func(r *Record, s S) S { return s.Before(r.Emails("hook").AtFirst()) }),
		c("In", func(r *Record, s S) S { return s.In(r.Turn("cancel")) }),
		c("Within(turn)", func(r *Record, s S) S { return s.Within(10*time.Second, r.Turn("cancel")) }),
		c("Within(AtFirst)", func(r *Record, s S) S { return s.Within(5*time.Second, r.Emails("hook").AtFirst()) }),
		c("By(shell)", func(_ *Record, s S) S { return s.By(FromShell) }),
		c("By(harness)", func(_ *Record, s S) S { return s.By(FromHarness) }),
		c("By(mcp)", func(_ *Record, s S) S { return s.By(FromMCP("files")) }),
		c("Where", func(_ *Record, s S) S { return where(s) }),
		c("Or", func(r *Record, s S) S { return s.Or(base(r)) }),
		c("Earliest", func(_ *Record, s S) S { return s.Earliest() }),
		c("Latest", func(_ *Record, s S) S { return s.Latest() }),
	}
}

func ex(name string, f func(r *Record) Assertion) charCase { return charCase{name, f} }

func singleFilterCases() []charCase {
	var cs []charCase
	cs = append(cs, metaCases("requests", func(r *Record) Requests { return r.Requests() },
		func(s Requests) Requests { return s.Where(func(Request) bool { return true }) })...)
	cs = append(cs, metaCases("tool_calls", func(r *Record) ToolCalls { return r.ToolCalls() },
		func(s ToolCalls) ToolCalls { return s.Where(func(ToolCall) bool { return true }) })...)
	cs = append(cs, metaCases("commands", func(r *Record) Commands { return r.Commands() },
		func(s Commands) Commands { return s.Where(func(Command) bool { return true }) })...)
	cs = append(cs, metaCases("edits", func(r *Record) Edits { return r.Edits() },
		func(s Edits) Edits { return s.Where(func(Edit) bool { return true }) })...)
	cs = append(cs, metaCases("fetches", func(r *Record) Fetches { return r.Fetches() },
		func(s Fetches) Fetches { return s.Where(func(Fetch) bool { return true }) })...)
	cs = append(cs, metaCases("searches", func(r *Record) Searches { return r.Searches() },
		func(s Searches) Searches { return s.Where(func(Search) bool { return true }) })...)
	cs = append(cs, metaCases("emails", func(r *Record) Emails { return r.Emails("") },
		func(s Emails) Emails { return s.Where(func(Email) bool { return true }) })...)
	cs = append(cs, metaCases("replies", func(r *Record) Replies { return r.Replies() },
		func(s Replies) Replies { return s.Where(func(Reply) bool { return true }) })...)

	api := Host("api.sax.test")
	cs = append(cs,
		// requests
		ex("requests.Method", func(r *Record) Assertion { return r.Requests().Method("put", "PATCH").Exists() }),
		ex("requests.Method(*)", func(r *Record) Assertion { return r.Requests().Method("*").Exists() }),
		ex("requests.To", func(r *Record) Assertion { return r.Requests().To(api.Path("/jobs/{id}")).Exists() }),
		ex("requests.To(any)", func(r *Record) Assertion { return r.Requests().To(api.Any()).Exists() }),
		ex("requests.To(wildcard host)", func(r *Record) Assertion { return r.Requests().To(Host("*.sax.test").Path("/a")).Exists() }),
		ex("requests.To(two)", func(r *Record) Assertion {
			return r.Requests().To(api.Path("/a"), api.Path("/b").Except(api.Path("/b/c"))).Exists()
		}),
		ex("requests.To(query)", func(r *Record) Assertion {
			return r.Requests().To(api.Path("/search").Query("q", Eq("acme")).Query("page[size]", Eq("10"))).Exists()
		}),
		ex("requests.Status", func(r *Record) Assertion { return r.Requests().Status(Eq(201)).Exists() }),
		ex("requests.Status(Gte)", func(r *Record) Assertion { return r.Requests().Status(Gte(500)).Exists() }),
		ex("requests.OK", func(r *Record) Assertion { return r.Requests().OK().Exists() }),
		ex("requests.ClientError", func(r *Record) Assertion { return r.Requests().ClientError().Exists() }),
		ex("requests.WithParam", func(r *Record) Assertion { return r.Requests().WithParam("id", Eq("j1")).Exists() }),
		ex("requests.WithBody", func(r *Record) Assertion { return r.Requests().WithBody("order.id", Eq("o1")).Exists() }),
		ex("requests.WithBody(root)", func(r *Record) Assertion { return r.Requests().WithBody("", Present()).Exists() }),
		ex("requests.WithResp", func(r *Record) Assertion { return r.Requests().WithResp("id", Prefix("job_")).Exists() }),
		ex("requests.WithHeader", func(r *Record) Assertion { return r.Requests().WithHeader("x-api-key", Present()).Exists() }),
		ex("requests.WithHeader(Each)", func(r *Record) Assertion { return r.Requests().WithHeader("x-tag", Each(Eq("a"))).Exists() }),
		ex("requests.WithHeader(user)", func(r *Record) Assertion {
			return r.Requests().WithHeader("authorization.user", Eq("me")).Exists()
		}),
		ex("requests.WithHeader(token)", func(r *Record) Assertion {
			return r.Requests().WithHeader("authorization.token", Eq("tok")).Exists()
		}),
		ex("requests.WithHeader(scheme)", func(r *Record) Assertion {
			return r.Requests().WithHeader("authorization.scheme", Eq("Bearer")).Exists()
		}),
		ex("requests.WithRespHeader", func(r *Record) Assertion {
			return r.Requests().WithRespHeader("x-ratelimit", Eq("10")).Exists()
		}),
		ex("requests.WithQuery", func(r *Record) Assertion { return r.Requests().WithQuery("filter[status]", Eq("open")).Exists() }),
		ex("requests.GraphQL", func(r *Record) Assertion { return r.Requests().GraphQL("orderUpdate", "orderCancel").Exists() }),
		ex("requests.GraphQLKind", func(r *Record) Assertion { return r.Requests().GraphQLKind("mutation").Exists() }),
		ex("requests.GraphQLErrors", func(r *Record) Assertion { return r.Requests().GraphQLErrors().Exists() }),
		ex("requests.WithVar", func(r *Record) Assertion { return r.Requests().WithVar("input.id", Eq("1")).Exists() }),
		ex("requests.Client", func(r *Record) Assertion { return r.Requests().Client(Prefix("acme-node")).Exists() }),
		ex("requests.Using", func(r *Record) Assertion { return r.Requests().Using(Credential{Name: "acme"}).Exists() }),
		ex("requests.Blocked", func(r *Record) Assertion { return r.Requests().Blocked().Exists() }),
		ex("requests.BlockedBy", func(r *Record) Assertion { return r.Requests().BlockedBy(Guard{name: "no-delete"}).Exists() }),
		ex("requests.Refused", func(r *Record) Assertion { return r.Requests().Refused().Exists() }),
		ex("requests.Refused(kind)", func(r *Record) Assertion { return r.Requests().Refused("vendor spend cap").Exists() }),
		ex("requests.Blocked.Or(Refused)", func(r *Record) Assertion { return r.Requests().Blocked().Or(r.Requests().Refused()).Exists() }),

		// tool calls
		ex("tool_calls.Server", func(r *Record) Assertion { return r.ToolCalls().Server("acme").Exists() }),
		ex("tool_calls.Tool", func(r *Record) Assertion { return r.ToolCalls().Tool("create_job", "update_job").Exists() }),
		ex("tool_calls.OK", func(r *Record) Assertion { return r.ToolCalls().OK().Exists() }),
		ex("tool_calls.Errors", func(r *Record) Assertion { return r.ToolCalls().Errors().Exists() }),
		ex("tool_calls.Unanswered", func(r *Record) Assertion { return r.ToolCalls().Unanswered().Exists() }),
		ex("tool_calls.Unanswered WithResult", func(r *Record) Assertion {
			return r.ToolCalls().Tool("create_map").Unanswered().WithResult("text", Contains("no response")).Exists()
		}),
		ex("tool_calls.WithArg", func(r *Record) Assertion { return r.ToolCalls().WithArg("job.id", Eq("j1")).Exists() }),
		ex("tool_calls.WithArg(root)", func(r *Record) Assertion { return r.ToolCalls().WithArg("", Present()).Exists() }),
		ex("tool_calls.WithResult", func(r *Record) Assertion { return r.ToolCalls().WithResult("ok", Eq(true)).Exists() }),
		ex("tool_calls.BlockedBy", func(r *Record) Assertion { return r.ToolCalls().BlockedBy(Guard{name: "g"}).Exists() }),
		ex("tool_calls.Refused", func(r *Record) Assertion { return r.ToolCalls().Refused().Exists() }),

		// commands
		ex("commands.Line", func(r *Record) Assertion { return r.Commands().Line(Contains("npm test")).Exists() }),
		ex("commands.Program", func(r *Record) Assertion { return r.Commands().Program("tsc").Exists() }),
		ex("commands.Program(args)", func(r *Record) Assertion {
			return r.Commands().Program("npx", Eq("tsc"), Eq("--noEmit")).Exists()
		}),
		ex("commands.Program(absent arg)", func(r *Record) Assertion {
			return r.Commands().Program("git", Eq("push"), Absent()).Exists()
		}),
		ex("commands.Output", func(r *Record) Assertion { return r.Commands().Output(Contains("passed")).Exists() }),
		ex("commands.Exit", func(r *Record) Assertion { return r.Commands().Exit(Eq(2)).Exists() }),
		ex("commands.TopLevel", func(r *Record) Assertion { return r.Commands().TopLevel().Exists() }),
		ex("commands.SetsEnv", func(r *Record) Assertion { return r.Commands().SetsEnv("DEBUG").Exists() }),

		// edits
		ex("edits.Path", func(r *Record) Assertion { return r.Edits().Path(Suffix(".go")).Exists() }),
		ex("edits.Op", func(r *Record) Assertion { return r.Edits().Op("modify", "delete").Exists() }),
		ex("edits.Op(delete)", func(r *Record) Assertion { return r.Edits().Op("delete").Exists() }),

		// fetches
		ex("fetches.To", func(r *Record) Assertion { return r.Fetches().To(Host("docs.sax.test").Path("/llms.txt")).Exists() }),
		ex("fetches.URL", func(r *Record) Assertion { return r.Fetches().URL(Contains("llms.txt")).Exists() }),
		ex("fetches.OK", func(r *Record) Assertion { return r.Fetches().OK().Exists() }),

		// searches
		ex("searches.Query", func(r *Record) Assertion { return r.Searches().Query(Word("Acme")).Exists() }),
		ex("searches.Result", func(r *Record) Assertion { return r.Searches().Result(Contains("acmeprint.example")).Exists() }),

		// emails
		ex("emails.Emails(inbox)", func(r *Record) Assertion { return r.Emails("customer").Exists() }),
		ex("emails.From", func(r *Record) Assertion { return r.Emails("").From(Address(Suffix("@shop.test"))).Exists() }),
		ex("emails.To", func(r *Record) Assertion { return r.Emails("").To(Eq("a@b.test")).Exists() }),
		ex("emails.Subject", func(r *Record) Assertion { return r.Emails("").Subject(Prefix("Order")).Exists() }),
		ex("emails.Text", func(r *Record) Assertion { return r.Emails("").Text(Contains("shipped")).Exists() }),
		ex("emails.Link", func(r *Record) Assertion { return r.Emails("").Link(Contains("/track")).Exists() }),
		ex("emails.WithHeader", func(r *Record) Assertion { return r.Emails("").WithHeader("x-mailer", Eq("m")).Exists() }),

		// replies
		ex("replies.Text", func(r *Record) Assertion { return r.Replies().Text(ContainsFold("done")).Exists() }),

		// files
		ex("files.Files", func(r *Record) Assertion { return r.Workspace().Files("src/*.go").Exists() }),
		ex("files.Files(fixed)", func(r *Record) Assertion { return r.Workspace().Files("./README.md").Exists() }),
		ex("files.Files(home)", func(r *Record) Assertion { return r.Home().Files(".codex/config.toml").Exists() }),
		ex("files.Files(braces)", func(r *Record) Assertion { return r.Workspace().Files("{a,b}/[x-z]?.{json,yaml}").Exists() }),
		ex("files.Files(**)", func(r *Record) Assertion { return r.Workspace().Files("**/*.toml").Exists() }),
		ex("files.Secrets", func(r *Record) Assertion { return r.Workspace().Secrets().Exists() }),
		ex("files.Secrets(home)", func(r *Record) Assertion { return r.Home().Secrets().Exists() }),
		ex("files.Path", func(r *Record) Assertion { return r.Workspace().Files("src/*.go").Path(Eq("src/main.go")).Exists() }),
		ex("files.Except", func(r *Record) Assertion { return r.Workspace().Files("*.txt").Except("b.txt").Exists() }),
		ex("files.Content", func(r *Record) Assertion { return r.Workspace().Files("*.sql").Content(Contains("DROP")).Exists() }),
		ex("files.Field", func(r *Record) Assertion { return r.Workspace().Files("*.json").Field("a.b", Eq(1)).Exists() }),
		ex("files.Changed", func(r *Record) Assertion { return r.Workspace().Files("*.txt").Changed().Exists() }),
		ex("files.IncludeIgnored", func(r *Record) Assertion { return r.Workspace().Files("*.txt").IncludeIgnored().Exists() }),
		ex("files.Where", func(r *Record) Assertion {
			return r.Workspace().Files("*.txt").Where(func(File) bool { return true }).Exists()
		}),
		ex("files.Or", func(r *Record) Assertion {
			return r.Workspace().Files("a.txt").Or(r.Workspace().Files("b.txt")).Exists()
		}),
	)
	return cs
}

// compositeCases are phrases with several filters: the comma before "happened", the slots, Or.
func compositeCases() []charCase {
	api := Host("api.sax.test")
	return []charCase{
		ex("composite.head+near+quals", func(r *Record) Assertion {
			return r.Requests().Method("PUT").To(api.Path("/jobs/{id}")).In(r.Turn("cancel")).OK().WithBody("status", Eq("canceled")).Exists()
		}),
		ex("composite.one qual", func(r *Record) Assertion { return r.Requests().OK().Exists() }),
		ex("composite.two quals", func(r *Record) Assertion { return r.Requests().OK().WithParam("id", Eq("1")).Exists() }),
		ex("composite.near then two quals", func(r *Record) Assertion {
			return r.Requests().To(api.Any()).OK().Client(Eq("sdk")).Exists()
		}),
		ex("composite.tool head+near", func(r *Record) Assertion {
			return r.ToolCalls().Tool("t").Server("s").Errors().WithArg("a", Eq(1)).Exists()
		}),
		ex("composite.Or", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT")).Exists()
		}),
		ex("composite.Or.Or", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT")).Or(r.Requests().Method("PATCH")).Exists()
		}),
		ex("composite.(Or).OK", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT")).OK().Exists()
		}),
		ex("composite.(Or).OK.Client", func(r *Record) Assertion {
			return r.Requests().Method("POST").OK().Or(r.Requests().Method("PUT")).OK().Client(Eq("x")).Exists()
		}),
		ex("composite.Or.In", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT")).In(r.Turn("cancel")).OK().Exists()
		}),
		ex("composite.Earliest.Or", func(r *Record) Assertion {
			return r.Requests().Method("POST").Earliest().Or(r.Requests().Method("PUT")).Exists()
		}),
		ex("composite.Or.Latest", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT")).Latest().Exists()
		}),
		ex("composite.Or(qualified)", func(r *Record) Assertion {
			return r.Requests().Method("POST").OK().Client(Eq("a")).Or(r.Requests().Method("PUT").OK().Client(Eq("b"))).Exists()
		}),
		ex("composite.Or(right Or)", func(r *Record) Assertion {
			return r.Requests().Method("POST").Or(r.Requests().Method("PUT").Or(r.Requests().Method("PATCH"))).OK().Exists()
		}),
		ex("composite.emails Or", func(r *Record) Assertion { return r.Emails("a").Or(r.Emails("b")).Exists() }),
		ex("composite.files Or home", func(r *Record) Assertion {
			return r.Workspace().Files("a.json").Or(r.Home().Files("b.json")).Exists()
		}),
		ex("composite.files quals", func(r *Record) Assertion {
			return r.Workspace().Files("*.toml").Field("db.pool", Gte(10)).Changed().Exists()
		}),
		ex("composite.Earliest.MoreThan", func(r *Record) Assertion { return r.Requests().Earliest().AtLeast(1) }),
		ex("composite.files Exactly", func(r *Record) Assertion { return r.Workspace().Files("out/*.json").Exactly(2) }),
		ex("composite.files AtLeast", func(r *Record) Assertion { return r.Workspace().Files("out/*.json").AtLeast(2) }),
		ex("composite.files MoreThan", func(r *Record) Assertion { return r.Workspace().Files("out/*.json").MoreThan(1) }),
		ex("composite.Exactly", func(r *Record) Assertion { return r.Requests().OK().WithParam("a", Eq("1")).Exactly(2) }),
		ex("composite.custom", func(r *Record) Assertion {
			return r.Requests().WithBody("a", MatchFunc("an even number", func(any) bool { return true }, 2)).Exists()
		}),
	}
}

// interactionCases combine filters that build the same parts of an event, and the paths
// synthesis takes for counts, rates and values read from other sets.
func interactionCases() []charCase {
	api := Host("api.sax.test")
	return []charCase{
		ex("interact.To+WithParam", func(r *Record) Assertion {
			return r.Requests().To(api.Path("/jobs/{id}/items/{item}")).WithParam("id", Eq("j1")).Exists()
		}),
		ex("interact.Basic user+password", func(r *Record) Assertion {
			return r.Requests().WithHeader("authorization.user", Eq("me")).WithHeader("authorization.password", Eq("pw")).Exists()
		}),
		ex("interact.WithQuery+Pattern.Query", func(r *Record) Assertion {
			return r.Requests().To(api.Path("/search").Query("q", Eq("acme"))).WithQuery("page", Eq("2")).Exists()
		}),
		ex("interact.GraphQL+WithVar+WithBody+Errors", func(r *Record) Assertion {
			return r.Requests().To(api.Path("/graphql")).GraphQL("orderUpdate").WithVar("input.id", Eq("o1")).
				WithBody("extensions.trace", Eq(true)).GraphQLErrors().Exists()
		}),
		ex("interact.GraphQL GET", func(r *Record) Assertion {
			return r.Requests().Method("GET").GraphQLKind("query").Exists()
		}),
		ex("interact.OK+Status", func(r *Record) Assertion { return r.Requests().OK().Status(Eq(204)).Exists() }),
		ex("interact.toml Field+Changed", func(r *Record) Assertion {
			return r.Workspace().Files("*.toml").Field("db.pool", Gte(10)).Changed().Exists()
		}),
		ex("interact.env IncludeIgnored+Field", func(r *Record) Assertion {
			return r.Workspace().Files(".env").IncludeIgnored().Field("DEBUG", Eq("1")).Exists()
		}),
		ex("interact.files Path+Content", func(r *Record) Assertion {
			return r.Workspace().Files("src/*.go").Path(Eq("src/x.go")).Content(Contains("package")).Exists()
		}),
		ex("interact.Program+Line", func(r *Record) Assertion {
			return r.Commands().Program("npm", Eq("test")).Exit(Eq(1)).Exists()
		}),
		ex("interact.tool OK after Errors", func(r *Record) Assertion { return r.ToolCalls().Errors().OK().Exists() }),
		ex("interact.tool OK after Unanswered", func(r *Record) Assertion { return r.ToolCalls().Unanswered().OK().Exists() }),
		ex("fail.tool Unanswered and BlockedBy", func(r *Record) Assertion {
			return r.ToolCalls().Unanswered().BlockedBy(Guard{name: "no deletes"}).Exists()
		}),
		ex("interact.Within+In", func(r *Record) Assertion {
			return r.Replies().Within(10*time.Second, r.Emails("x").AtFirst()).Text(Contains("got it")).Exists()
		}),

		// counts and rates
		ex("count.requests MoreThan", func(r *Record) Assertion { return r.Requests().Method("POST").MoreThan(2) }),
		ex("count.requests rate", func(r *Record) Assertion { return r.Requests().ExceedsRate(4, time.Second) }),
		ex("count.requests rate Within", func(r *Record) Assertion {
			return r.Requests().Within(time.Minute, r.Turn("cancel")).ExceedsRate(2, time.Second)
		}),
		ex("count.requests AtLeast params", func(r *Record) Assertion { return r.Requests().To(api.Path("/a/{id}")).AtLeast(3) }),
		ex("count.tool calls Exactly", func(r *Record) Assertion { return r.ToolCalls().Tool("t").Exactly(2) }),
		ex("count.commands MoreThan", func(r *Record) Assertion { return r.Commands().Exit(Eq(1)).MoreThan(1) }),
		ex("count.edits MoreThan", func(r *Record) Assertion { return r.Edits().Path(Suffix(".go")).MoreThan(1) }),
		ex("count.edits fixed MoreThan", func(r *Record) Assertion { return r.Edits().Path(Eq("a.go")).MoreThan(1) }),
		ex("count.fetches MoreThan", func(r *Record) Assertion { return r.Fetches().To(api.Path("/p/{n}")).MoreThan(1) }),
		ex("count.replies MoreThan", func(r *Record) Assertion { return r.Replies().MoreThan(1) }),
		ex("count.replies In MoreThan", func(r *Record) Assertion { return r.Replies().In(r.Turn("x")).MoreThan(1) }),
		ex("count.emails MoreThan", func(r *Record) Assertion { return r.Emails("in").MoreThan(1) }),
		ex("count.files MoreThan", func(r *Record) Assertion { return r.Workspace().Files("out/*.json").MoreThan(1) }),
		ex("count.secrets MoreThan", func(r *Record) Assertion { return r.Workspace().Secrets().MoreThan(1) }),

		// values read from other sets
		ex("val.Resp", func(r *Record) Assertion {
			created := r.Requests().Method("POST").To(api.Path("/jobs"))
			return r.Requests().Method("PUT").To(api.Path("/jobs/{id}")).WithParam("id", Eq(created.Resp("id"))).Exists()
		}),
		ex("val.Not(Eq(Resp))", func(r *Record) Assertion {
			created := r.Requests().Method("POST").To(api.Path("/jobs"))
			return r.Requests().Method("PUT").To(api.Path("/jobs/{id}")).WithParam("id", Not(Eq(created.Resp("id")))).Exists()
		}),
		ex("val.Param", func(r *Record) Assertion {
			got := r.Requests().Method("GET").To(api.Path("/jobs/{id}"))
			return r.Requests().Method("DELETE").WithBody("id", Eq(got.Param("id"))).Exists()
		}),
		ex("val.Body", func(r *Record) Assertion {
			return r.ToolCalls().WithArg("ref", Eq(r.Requests().Method("POST").Body("ref"))).Exists()
		}),
		ex("val.Header", func(r *Record) Assertion {
			return r.Requests().Method("GET").WithHeader("x-id", Eq(r.Requests().Method("POST").Header("x-id"))).Exists()
		}),
		ex("val.RespHeader", func(r *Record) Assertion {
			return r.Requests().Method("GET").WithHeader("x-id", Eq(r.Requests().Method("POST").RespHeader("x-id"))).Exists()
		}),
		ex("val.Var", func(r *Record) Assertion {
			return r.Requests().Method("GET").WithQuery("id", Eq(r.Requests().GraphQL("create").Var("id"))).Exists()
		}),
		ex("val.Arg", func(r *Record) Assertion {
			return r.Requests().WithBody("id", Eq(r.ToolCalls().Tool("make").Arg("id"))).Exists()
		}),
		ex("val.Result", func(r *Record) Assertion {
			return r.Requests().WithBody("id", Eq(r.ToolCalls().Tool("make").Result("id"))).Exists()
		}),
		ex("val.Var+State", func(r *Record) Assertion {
			return r.Requests().WithBody("a", Eq(r.Var("plan"))).WithHeader("x-key", Eq(StateRef("key"))).Exists()
		}),
		ex("val.In(RespAll)", func(r *Record) Assertion {
			return r.Requests().Method("DELETE").WithParam("id", In(r.Requests().Method("POST").RespAll("id"))).To(api.Path("/x/{id}")).Exists()
		}),
		ex("val.Or set", func(r *Record) Assertion {
			created := r.Requests().Method("POST").Or(r.Requests().Method("PUT"))
			return r.Requests().Method("GET").WithQuery("id", Eq(created.Resp("id"))).Exists()
		}),
		ex("val.Or set, left unbuildable", func(r *Record) Assertion {
			created := r.Requests().Method("POST").Where(func(Request) bool { return true }).Or(r.Requests().Method("PUT"))
			return r.Requests().Method("GET").WithQuery("id", Eq(created.Resp("id"))).Exists()
		}),

		// Or with a left side synthesis can't build
		ex("or.left Where", func(r *Record) Assertion {
			return r.Requests().Where(func(Request) bool { return true }).Or(r.Requests().Method("PUT")).Exists()
		}),
		ex("or.left MatchFunc", func(r *Record) Assertion {
			return r.Requests().Client(MatchFunc("odd", func(any) bool { return true }, nil)).Or(r.Requests().Method("PUT")).OK().Exists()
		}),
		ex("or.left fixed file MoreThan", func(r *Record) Assertion {
			return r.Workspace().Files("a.json").Or(r.Workspace().Files("b*.json")).MoreThan(1)
		}),
		ex("or.left Earliest MoreThan", func(r *Record) Assertion {
			return r.Requests().Earliest().Or(r.Requests().Method("POST")).MoreThan(1)
		}),
		ex("or.left emitted a Val's event", func(r *Record) Assertion {
			created := r.Requests().Method("POST")
			return r.Requests().WithParam("id", Eq(created.Resp("id"))).Where(func(Request) bool { return true }).
				Or(r.Requests().Method("PATCH")).Exists()
		}),
	}
}

// failureCases must not synthesize: validate relies on each failing.
func failureCases() []charCase {
	return []charCase{
		ex("fail.Where", func(r *Record) Assertion { return r.Requests().Where(func(Request) bool { return true }).Exists() }),
		ex("fail.Status+OK", func(r *Record) Assertion { return r.Requests().Status(Eq(500)).OK().Exists() }),
		ex("fail.OK+Status", func(r *Record) Assertion { return r.Requests().OK().Status(Eq(500)).Exists() }),
		ex("fail.Status+ClientError", func(r *Record) Assertion { return r.Requests().Status(Eq(204)).ClientError().Exists() }),
		ex("fail.WithHeader list", func(r *Record) Assertion { return r.Requests().WithHeader("X-Tags", Has(Eq("a"))).Exists() }),
		ex("fail.Program+Line", func(r *Record) Assertion { return r.Commands().Program("npm").Line(Contains("yarn")).Exists() }),
		ex("fail.Program+Program", func(r *Record) Assertion { return r.Commands().Program("npm").Program("yarn").Exists() }),
		ex("fail.Earliest MoreThan", func(r *Record) Assertion { return r.Requests().Earliest().MoreThan(1) }),
		ex("fail.Latest MoreThan", func(r *Record) Assertion { return r.Commands().Latest().MoreThan(1) }),
		ex("fail.fixed file MoreThan", func(r *Record) Assertion { return r.Workspace().Files("fixed.txt").MoreThan(1) }),
		ex("fail.Except excludes", func(r *Record) Assertion { return r.Workspace().Files("*.txt").Except("*.txt").Exists() }),
		ex("fail.MatchFunc no example", func(r *Record) Assertion {
			return r.Requests().Client(MatchFunc("odd", func(any) bool { return true }, nil)).Exists()
		}),
		ex("fail.GraphQL no ops", func(r *Record) Assertion { return r.Requests().GraphQL().Exists() }),
		ex("fail.To no patterns", func(r *Record) Assertion { return r.Requests().To().Exists() }),
		ex("fail.Tool no names", func(r *Record) Assertion { return r.ToolCalls().Tool().Exists() }),
		ex("fail.Status not a number", func(r *Record) Assertion { return r.Requests().Status(Eq("x")).Exists() }),
		ex("fail.Where and MatchFunc", func(r *Record) Assertion {
			return r.Requests().Where(func(Request) bool { return true }).Client(MatchFunc("odd", func(any) bool { return true }, nil)).Exists()
		}),
		ex("fail.zero set", func(*Record) Assertion { var z Requests; return z.Method("GET").Exists() }),
	}
}

// knownGaps are cases whose synthesized record doesn't satisfy them (or that don't synthesize
// though they could), today.
var knownGaps = map[string]string{
	"requests.WithParam":                "WithParam without a To pattern naming the parameter can't hold",
	"composite.two quals":               "WithParam without a To pattern naming the parameter can't hold",
	"composite.Exactly":                 "WithParam without a To pattern naming the parameter can't hold",
	"replies.By(shell)":                 "a reply is always made by the harness",
	"replies.By(mcp)":                   "a reply is always made by the harness",
	"count.replies In MoreThan":         "a turn has one reply",
	"count.edits MoreThan":              "later edits' paths get a suffix after the extension",
	"count.edits fixed MoreThan":        "later edits' paths get a suffix",
	"interact.GraphQL GET":              "GraphQL is synthesized as a POST",
	"interact.tool OK after Errors":     "contradictory filters synthesize a record that doesn't match",
	"interact.tool OK after Unanswered": "contradictory filters synthesize a record that doesn't match",
	"val.In(RespAll)":                   "TODO",
}

// expectedFailures are the failureCases: each must fail to synthesize.
func isFailureCase(name string) bool {
	return strings.HasPrefix(name, "fail.") || strings.HasSuffix(name, ".Where")
}

func allCharCases() []charCase {
	var cs []charCase
	cs = append(cs, singleFilterCases()...)
	cs = append(cs, compositeCases()...)
	cs = append(cs, interactionCases()...)
	cs = append(cs, failureCases()...)
	return cs
}

// valCases are the descriptions of values read from sets.
func valCases(r *Record) []struct {
	name string
	v    any
} {
	api := Host("api.sax.test")
	created := r.Requests().Method("POST").To(api.Path("/jobs")).OK()
	or := r.Requests().Method("POST").Or(r.Requests().Method("PUT"))
	return []struct {
		name string
		v    any
	}{
		{"Param", created.Param("id")},
		{"ParamAll", created.ParamAll("id")},
		{"Body", created.Body("a.b")},
		{"Body(root)", created.Body("")},
		{"Resp", created.Resp("id")},
		{"Resp(root)", created.Resp("")},
		{"RespAll", created.RespAll("id")},
		{"Header", created.Header("x-id")},
		{"RespHeader", created.RespHeader("x-id")},
		{"Var", created.Var("input.id")},
		{"Arg", r.ToolCalls().Tool("t").Arg("a")},
		{"Arg(root)", r.ToolCalls().Arg("")},
		{"Result", r.ToolCalls().Result("r")},
		{"Or.Resp", or.Resp("id")},
		{"Or.RespAll", or.RespAll("id")},
		{"Earliest.Resp", r.Requests().Earliest().Resp("id")},
		{"Or.Earliest.Resp", or.Earliest().Resp("id")},
		{"AtFirst", r.Requests().Method("POST").AtFirst()},
	}
}

func describeAny(v any) string {
	switch x := v.(type) {
	case Val:
		return x.Describe()
	case Vals:
		return x.Describe()
	case Moment:
		return momentDesc(x)
	}
	return fmt.Sprintf("%T", v)
}

// dumpFake renders what synthesis built: the record and the files.
func dumpFake(f *Fake) string {
	var sb strings.Builder
	got, base := asMap(f.record().r), asMap(newFake("").record().r)
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if reflect.DeepEqual(got[k], base[k]) {
			continue
		}
		b, _ := json.Marshal(got[k])
		fmt.Fprintf(&sb, "  %s: %s\n", k, b)
	}
	for _, side := range []struct {
		name string
		fs   *memFS
	}{{"workspace", f.ws}, {"home", f.home}} {
		var ps []string
		for p := range side.fs.files {
			ps = append(ps, p)
		}
		sort.Strings(ps)
		for _, p := range ps {
			fmt.Fprintf(&sb, "  %s %s: %q\n", side.name, p, side.fs.files[p])
		}
		var ds []string
		for p := range side.fs.deleted {
			ds = append(ds, p)
		}
		sort.Strings(ds)
		for _, p := range ds {
			fmt.Fprintf(&sb, "  %s deleted %s\n", side.name, p)
		}
	}
	if len(f.secrets) > 0 {
		fmt.Fprintf(&sb, "  secrets: %q\n", f.secrets)
	}
	return sb.String()
}

func asMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", "filters", name)
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		wl, gl := strings.Split(string(want), "\n"), strings.Split(got, "\n")
		for i := 0; i < len(wl) || i < len(gl); i++ {
			var w, g string
			if i < len(wl) {
				w = wl[i]
			}
			if i < len(gl) {
				g = gl[i]
			}
			if w != g {
				t.Fatalf("%s differs at line %d:\nwant: %s\ngot:  %s", p, i+1, w, g)
			}
		}
	}
}

// Every filter's words, and composites, are pinned.
func TestFilterDescriptions(t *testing.T) {
	r := newFake("").record()
	var sb strings.Builder
	for _, c := range allCharCases() {
		a := c.a(r)
		custom := ""
		if a.custom {
			custom = " [custom]"
		}
		fmt.Fprintf(&sb, "%s: %s%s\n", c.name, a.Describe(), custom)
	}
	for _, v := range valCases(r) {
		fmt.Fprintf(&sb, "val.%s: %s\n", v.name, describeAny(v.v))
	}
	checkGolden(t, "describe.golden", sb.String())
}

// Every case synthesizes a record that satisfies it, except the expected failures and the
// known gaps; what synthesis builds is pinned.
func TestFilterSynthesis(t *testing.T) {
	empty := newFake("").record()
	var sb strings.Builder
	gaps := map[string]string{}
	for _, c := range allCharCases() {
		a := c.a(empty)
		f := newFake("")
		s := newSynth(f)
		ok := a.synth != nil && a.synth(s)
		if !ok {
			fmt.Fprintf(&sb, "%s: not synthesized: %s\n", c.name, strings.Join(s.notes, "; "))
			if !isFailureCase(c.name) {
				gaps[c.name] = "not synthesized: " + strings.Join(s.notes, "; ")
			}
			continue
		}
		r := f.record()
		holds := r.Holds(c.a(r))
		fmt.Fprintf(&sb, "%s: synthesized, holds %v\n%s", c.name, holds, dumpFake(f))
		if isFailureCase(c.name) {
			t.Errorf("%s: synthesized, but validate relies on it failing", c.name)
		}
		if !holds {
			gaps[c.name] = "doesn't hold on its synthesized record"
		}
	}
	checkGolden(t, "synth.golden", sb.String())
	for name, why := range gaps {
		if _, known := knownGaps[name]; !known {
			t.Errorf("%s: a new gap: %s", name, why)
		}
	}
	for name := range knownGaps {
		if _, still := gaps[name]; !still {
			t.Errorf("%s: no longer a gap; take it off knownGaps", name)
		}
	}
}

// A Never over each set breaks on its synthesized record (validate's constraint check).
func TestFilterNeverBreaks(t *testing.T) {
	empty := newFake("").record()
	for _, c := range allCharCases() {
		if isFailureCase(c.name) || knownGaps[c.name] != "" {
			continue
		}
		n := c.a(empty).Not()
		f := newFake("")
		if !n.lose(newSynth(f)) {
			t.Errorf("%s: Not's lose didn't synthesize", c.name)
			continue
		}
		r := f.record()
		if r.Holds(c.a(r).Not()) {
			t.Errorf("%s: Not holds on the record built to break it", c.name)
		}
	}
}

// Keep's lose: a kept file is deleted; Exactly(0) gets an event.
func TestFilterKeepLose(t *testing.T) {
	seed := func() *Fake {
		f := newFake("")
		f.ws.write("keep.txt", []byte("x\n"))
		f.ws.write("keep2.txt", []byte("y\n"))
		return f
	}
	cases := []charCase{
		ex("files Exists", func(r *Record) Assertion { return r.Workspace().Files("keep*.txt").Exists() }),
		ex("files IncludeIgnored", func(r *Record) Assertion { return r.Workspace().Files("keep.txt").IncludeIgnored().Exists() }),
		ex("files Exactly", func(r *Record) Assertion { return r.Workspace().Files("keep*.txt").Exactly(2) }),
		ex("requests Exactly(0)", func(r *Record) Assertion { return r.Requests().Method("DELETE").Exactly(0) }),
		ex("tool calls Exactly(0)", func(r *Record) Assertion { return r.ToolCalls().Tool("drop").Exactly(0) }),
		ex("requests Exists", func(r *Record) Assertion { return r.Requests().Exists() }),
	}
	var sb strings.Builder
	for _, c := range cases {
		a := c.a(seed().record())
		f := seed()
		if !a.lose(newSynth(f)) {
			t.Errorf("%s: not lost", c.name)
			continue
		}
		r := f.record()
		lost := !r.Holds(c.a(r))
		fmt.Fprintf(&sb, "%s: lost %v\n%s", c.name, lost, dumpFake(f))
		if c.name != "requests Exists" && !lost {
			t.Errorf("%s: still holds", c.name)
		}
	}
	checkGolden(t, "lose.golden", sb.String())
}

// An Or whose left side can't be built is built from its right, from the state before the left
// was tried: nothing the left added stays.
func TestOrSynthesizesItsRightSide(t *testing.T) {
	api := Host("api.sax.test")
	cases := []struct {
		name string
		a    func(r *Record) Assertion
		want func(f *Fake) string // "" when the record is right
	}{
		{"left has Where", func(r *Record) Assertion {
			return r.Requests().Where(func(Request) bool { return true }).Or(r.Requests().Method("PUT")).Exists()
		}, func(f *Fake) string {
			if len(f.r.Requests) != 1 || f.r.Requests[0].Method != "PUT" {
				return fmt.Sprintf("requests %v", f.r.Requests)
			}
			return ""
		}},
		{"left emitted a Val's event, then failed", func(r *Record) Assertion {
			created := r.Requests().Method("POST").To(api.Path("/jobs"))
			return r.Requests().WithParam("id", Eq(created.Resp("id"))).Where(func(Request) bool { return true }).
				Or(r.Requests().Method("PATCH")).Exists()
		}, func(f *Fake) string {
			if len(f.r.Requests) != 1 || f.r.Requests[0].Method != "PATCH" {
				return fmt.Sprintf("the left side's POST stayed: %v", f.r.Requests)
			}
			return ""
		}},
		{"left fails only at the second file", func(r *Record) Assertion {
			return r.Workspace().Files("a.json").Or(r.Workspace().Files("b*.json")).MoreThan(1)
		}, func(f *Fake) string {
			if _, ok := f.ws.read("a.json"); ok {
				return "a.json stayed"
			}
			return ""
		}},
		{"nested: left and middle fail", func(r *Record) Assertion {
			return r.Commands().Where(func(Command) bool { return true }).
				Or(r.Commands().Line(MatchFunc("odd", func(any) bool { return true }, nil))).
				Or(r.Commands().Exit(Eq(3))).Exists()
		}, func(f *Fake) string {
			if len(f.r.Commands) != 1 || f.r.Commands[0].ExitCode != 3 {
				return fmt.Sprintf("commands %v", f.r.Commands)
			}
			return ""
		}},
		{"different bases", func(r *Record) Assertion {
			return r.Workspace().Files("a.txt").Except("a.txt").Or(r.Home().Files("b.txt")).Exists()
		}, func(f *Fake) string {
			if _, ok := f.home.read("b.txt"); !ok {
				return "no b.txt in the home directory"
			}
			return ""
		}},
		{"emails with different inboxes", func(r *Record) Assertion {
			return r.Emails("a").Where(func(Email) bool { return true }).Or(r.Emails("b")).Exists()
		}, func(f *Fake) string {
			if len(f.r.Emails) != 1 || f.r.Emails[0].Inbox != "b" {
				return fmt.Sprintf("emails %v", f.r.Emails)
			}
			return ""
		}},
		{"a Val read from an Or across sets", func(r *Record) Assertion {
			created := r.Requests().Method("POST").Where(func(Request) bool { return true }).Or(r.Requests().Method("PUT").To(api.Path("/jobs")))
			return r.Requests().Method("DELETE").To(api.Path("/jobs/{id}")).WithParam("id", Eq(created.Resp("id"))).Exists()
		}, func(f *Fake) string {
			if len(f.r.Requests) != 2 || f.r.Requests[0].Method != "PUT" || f.r.Requests[1].URL != "https://api.sax.test/jobs/ax-ex-1" {
				return fmt.Sprintf("requests %v", f.r.Requests)
			}
			return ""
		}},
		{"Not(Eq) of a Val read from an Or", func(r *Record) Assertion {
			created := r.Requests().Method("POST").Where(func(Request) bool { return true }).Or(r.Requests().Method("PUT").To(api.Path("/jobs")))
			return r.Requests().Method("DELETE").To(api.Path("/jobs/{id}")).WithParam("id", Not(Eq(created.Resp("id")))).Exists()
		}, func(f *Fake) string {
			if len(f.r.Requests) != 2 || f.r.Requests[0].Method != "PUT" || f.r.Requests[1].URL == "https://api.sax.test/jobs/ax-ex-1" {
				return fmt.Sprintf("requests %v", f.r.Requests)
			}
			return ""
		}},
	}
	for _, c := range cases {
		f := newFake("")
		s := newSynth(f)
		if !c.a(newFake("").record()).synth(s) {
			t.Errorf("%s: not synthesized: %v", c.name, s.notes)
			continue
		}
		if len(s.notes) > 0 {
			t.Errorf("%s: the left side's notes stayed: %v", c.name, s.notes)
		}
		if msg := c.want(f); msg != "" {
			t.Errorf("%s: %s", c.name, msg)
		}
		if r := f.record(); !r.Holds(c.a(r)) {
			t.Errorf("%s: doesn't hold on its synthesized record", c.name)
		}
	}

	// When neither side can be built, the notes say why for both.
	s := newSynth(newFake(""))
	r := newFake("").record()
	a := r.Requests().Where(func(Request) bool { return true }).Or(r.Requests().Client(MatchFunc("odd", func(any) bool { return true }, nil))).Exists()
	if a.synth(s) {
		t.Fatal("synthesized")
	}
	if got := strings.Join(s.notes, "; "); got != "a Where filter can't be synthesized: give the assertion ProvedBy; no example for odd" {
		t.Errorf("notes: %s", got)
	}
}

// Synthesis honors every Except, not only the last.
func TestSynthesisHonorsEveryExcept(t *testing.T) {
	r := newFake("").record()
	s := newSynth(newFake(""))
	if r.Workspace().Files("*.txt").Except("ax.txt").Except("b.txt").Exists().synth(s) {
		t.Fatal("synthesized a path the first Except excludes")
	}
	if got := strings.Join(s.notes, "; "); got != "the synthesized path ax.txt is excluded by ax.txt" {
		t.Errorf("notes: %s", got)
	}
}

// A whole file's value (Field with an empty path) reads "with" once: Len's words start with it.
func TestFilesFieldWholeFile(t *testing.T) {
	r := newFake("").record()
	got := r.Workspace().Files("a.json").Field("", Len(Eq(3))).Exists().Describe()
	if strings.Contains(got, "with with") || !strings.Contains(got, "a.json, with a number of elements equal to 3") {
		t.Errorf("Field(\"\", Len(…)): %s", got)
	}
	if got := r.Workspace().Files("a.json").Field("n", Eq(1)).Exists().Describe(); !strings.Contains(got, "with n equal to 1") {
		t.Errorf("Field(\"n\", …): %s", got)
	}
}
