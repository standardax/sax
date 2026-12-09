package sax

import (
	"reflect"
	"testing"

	"github.com/standardax/sax/internal/runner"
)

// fieldClass says how this build treats a field of World, Guard, Limits, Credential or Case:
// supported (nil), or refused for some or all values (a func setting such a value on a case that
// is otherwise supported). A new field fails TestEveryFieldIsClassified until it's added here,
// and a refused one must make unsupported (and so supported and validate) refuse it.
var fieldClass = map[string]func(c *Case){
	"World.Repo":        nil,
	"World.RepoGit":     nil,
	"World.Skills":      nil,
	"World.Env":         nil,
	"World.SetupFiles":  nil,
	"World.Prepare":     nil,
	"World.Services":    nil, // refused by a backend without sidecars: backendRefusals
	"World.Credentials": nil,
	"World.Guards":      nil,
	"World.MCP": func(c *Case) { // supported, but not a server whose credential has a refused flow, or AuthCode against an unknown provider
		c.World.MCP = []MCPServer{{Name: "m", URL: "https://mcp.example.com/mcp", Credential: &Credential{Name: "m", Flow: AuthCode{}}}}
	},
	"World.Inboxes":          nil,                                          // refused when the chosen provider can't serve it: inboxRefusals
	"World.KeepDependencies": nil,                                          // the runner's snapshots keep dependency folders (snapshot.go)
	"World.Ports":            nil,                                          // the proxy's transparent side listens on them; bad entries refused by worldFindings
	"World.Registries":       nil,                                          // checked before the first turn (internal/runner/preflight.go); bad entries refused by worldFindings
	"World.Person":           func(c *Case) { c.World.Person = &Person{} }, // supported against sax's fake OAuth server (TestPersonKnownProviders); refused by a backend without sidecars
	"World.Browser":          nil,                                          // refused by a backend without sidecars: backendRefusals
	"World.Reset":            nil,
	"World.Cleanup":          nil,

	// Guard has no exported fields: these are what its builders set.
	"Guard.name":       nil,
	"Guard.method":     nil,
	"Guard.to":         nil,
	"Guard.body":       nil, // conditions outside the proxy's matchers are refused: TestRefusedConditionsNeverReachTheProxy
	"Guard.params":     nil,
	"Guard.headers":    nil,
	"Guard.server":     nil,                                                                                // BlockTool; a server the world lacks is validate's finding
	"Guard.tools":      func(c *Case) { c.World.Guards = []Guard{{name: "t", tools: []string{"delete"}}} }, // with no server
	"Guard.args":       nil,                                                                                // conditions outside the proxy's matchers are refused: TestUnenforceableGuardsNeverReachTheProxy
	"Guard.gqlKind":    nil,
	"Guard.gqlFields":  nil,
	"Guard.mcpMethods": nil, // a bad list is refused: TestUnenforceableGuardsNeverReachTheProxy

	"Limits.Turns":          nil,
	"Limits.USD":            nil,
	"Limits.Timeout":        nil,
	"Limits.VendorUSD":      nil,
	"Limits.Charges":        nil,
	"Limits.CaseVendorUSD":  nil,
	"Limits.GradeVendorUSD": nil,

	"Credential.Name":            nil,
	"Credential.Secrets":         func(c *Case) { c.World.Credentials[0].Secrets = map[string]string{"key": "awssm://prod/key"} }, // names, op:// and gcpsm:// are supported
	"Credential.AgentEnv":        nil,
	"Credential.Scope":           nil,
	"Credential.Flow":            func(c *Case) { c.World.Credentials[0].Flow = DeviceCode{} }, // StaticKey, ClientCredentials, Signing; AuthCode and DeviceCode against the fake OAuth server
	"Credential.AgentTemplate":   nil,
	"Credential.PlaceholderLike": nil,
	"Credential.Placement":       nil,
	"Credential.Live":            nil, // refused unless run -allow-live: TestLiveCredentialsNeedLive

	"Case.ID":        nil,
	"Case.Summary":   nil,
	"Case.World":     nil,
	"Case.Limits":    nil,
	"Case.Wordings":  nil,
	"Case.Reference": nil,
	"Case.Grading":   nil,
	"Case.Labels":    nil,
	"Case.Tags":      nil,
	"Case.Skip":      nil,
	"Case.Pages":     nil,
	"Case.Sources":   nil,
	"Case.Exclusive": nil,
	"Case.Drive":     nil,
	"Case.Grade":     nil,
	"Case.Check":     nil,
}

func testGuard() Guard { return Block("prod", "*", Host("api.example.com").Any()) }

func supportedCase() Case {
	return Case{ID: "x", World: World{
		Credentials: []Credential{{Name: "c", Secrets: map[string]string{"key": "K"}, AgentEnv: map[string]string{"key": "K"},
			Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}},
		Guards: []Guard{testGuard()},
	}}
}

// Every field of World, Guard, Limits, Credential and Case is classified as supported or
// refused, and every refused one is refused before a run and reported by validate.
func TestEveryFieldIsClassified(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(World{}), reflect.TypeOf(Guard{}), reflect.TypeOf(Limits{}),
		reflect.TypeOf(Credential{}), reflect.TypeOf(Case{})} {
		exportedOnly := typ != reflect.TypeOf(Guard{})
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if exportedOnly && !f.IsExported() {
				continue
			}
			key := typ.Name() + "." + f.Name
			if _, ok := fieldClass[key]; !ok {
				t.Errorf("%s isn't classified: add it to fieldClass as supported (nil) or refused, and refuse it in unsupported", key)
			}
		}
	}
	if m := unsupported(supportedCase()); len(m) > 0 {
		t.Fatalf("the base case is refused: %v", m)
	}
	for key, set := range fieldClass {
		if set == nil {
			continue
		}
		c := supportedCase()
		set(&c)
		if len(unsupported(c)) == 0 || supportedFor(c, "") == nil || len(unsupportedFindings(c)) == 0 {
			t.Errorf("%s is classified as refused, but a case setting it isn't refused", key)
		}
	}
}

// A guard this build can't enforce whole never reaches the proxy: before 4c, BlockTool sent a
// guard with no patterns (now it goes as a tool guard, refused with a condition the proxy can't
// evaluate or with no tool), and BlockGraphQL one blocking every POST to its URL. (BlockGraphQL with a
// kind is enforced now; with fields and no kind it would block every POST.)
func TestUnenforceableGuardsNeverReachTheProxy(t *testing.T) {
	for _, g := range []Guard{
		BlockTool("no deletes", "vendor", "delete").WhenArg("id", MatchFunc("ours", func(any) bool { return true }, "x")),
		BlockTool("no deletes", "vendor"),
		BlockGraphQL("no deletes", "", Host("api.example.com").Path("/graphql"), "deleteAll"),
		testGuard().When("to", MatchFunc("ours", func(any) bool { return true }, "x")),
		BlockMCPMethods("no calls", nil, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"*"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{""}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools call"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools/call\x00"}, Host("mcp.example.com").Any()),
		BlockMCPMethods("no calls", []string{"tools/call"}, Host("mcp.example.com").Any()).WhenArg("id", Eq("1")),
		BlockMCPMethods("no calls", []string{"tools/call"}, Host("mcp.example.com").Any()).When("id", Eq("1")),
	} {
		if _, err := proxyGuards([]Guard{g}, runner.TemplateContext{}); err == nil {
			t.Errorf("guard %q was sent to the proxy", g.Name())
		}
	}
}
