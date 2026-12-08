package harness

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/query"
)

// Register refuses a Def whose hosts match too much, whose key may go outside its hosts, whose
// state leaves the home, or that runs a CLI while tools-only.
func TestRegisterRefusesMalformedDefs(t *testing.T) {
	ok := Def{Name: "x", Rank: 1, CLI: "x", KeyScope: []pattern.Spec{{Host: "api.x.dev", Path: "/*"}}, Hosts: []string{"*.x.dev", "github.com/x/*"},
		State: []string{".x/state"}}
	if err := check(ok); err != nil {
		t.Fatalf("a good Def: %v", err)
	}
	for why, change := range map[string]func(d *Def){
		"no name":             func(d *Def) { d.Name = "" },
		"host *":              func(d *Def) { d.Hosts = append(d.Hosts, "*") },
		"a bare TLD":          func(d *Def) { d.Hosts = append(d.Hosts, "dev") },
		"a wildcard TLD":      func(d *Def) { d.Hosts = append(d.Hosts, "*.dev/x") },
		"a broad key scope":   func(d *Def) { d.KeyScope = []pattern.Spec{{Host: "*.com"}} },
		"scope off its hosts": func(d *Def) { d.KeyScope = []pattern.Spec{{Host: "api.other.dev"}} },
		"a broad provider": func(d *Def) {
			d.Providers = map[string]Provider{"p": {KeyVar: "K", Scope: []pattern.Spec{{Host: "*.ai"}}}}
		},
		"absolute state": func(d *Def) { d.State = []string{"/etc"} },
		"state outside":  func(d *Def) { d.State = []string{"a/../../b"} },
		"tools-only CLI": func(d *Def) { d.ToolsOnly = true },
	} {
		d := ok
		change(&d)
		if err := check(d); err == nil {
			t.Errorf("%s: registered", why)
		}
	}
}

// With nothing registered, a lookup panics rather than answer as if no harness existed.
func TestEmptyRegistryPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "builtin") {
			t.Errorf("recovered %v", r)
		}
	}()
	Agents()
}

// Lookup and All give copies: changing one changes no other caller's Def.
func TestLookupIsACopy(t *testing.T) {
	match := map[string]query.Matcher{"q": {Op: "any_of", Of: []query.Matcher{{Op: "eq", Value: map[string]any{"k": "v"}}}, Values: []any{[]any{"x"}}}}
	Register(Def{Name: "copied", Rank: 1, Hosts: []string{"api.x.dev"}, KeyScope: []pattern.Spec{{Host: "api.x.dev", Query: map[string]string{"a": "b"}, QueryMatch: match}},
		State: []string{".x"}, Providers: map[string]Provider{"p": {KeyVar: "K", Scope: []pattern.Spec{{Host: "api.p.dev"}}}}})
	t.Cleanup(func() { Unregister("copied") })
	d, _ := Lookup("copied")
	d.Hosts[0], d.KeyScope[0].Host, d.KeyScope[0].Query["a"], d.State[0] = "*.evil", "evil", "evil", "/"
	d.Providers["p"].Scope[0].Host = "evil"
	d.Providers["q"] = Provider{}
	d.KeyScope[0].QueryMatch["q"].Of[0].Value.(map[string]any)["k"] = "evil"
	d.KeyScope[0].QueryMatch["q"].Values[0].([]any)[0] = "evil"
	a := All()[0]
	a.Hosts[0] = "evil"
	again, _ := Lookup("copied")
	if again.Hosts[0] != "api.x.dev" || again.KeyScope[0].Host != "api.x.dev" || again.KeyScope[0].Query["a"] != "b" ||
		again.State[0] != ".x" || again.Providers["p"].Scope[0].Host != "api.p.dev" || len(again.Providers) != 1 ||
		again.KeyScope[0].QueryMatch["q"].Of[0].Value.(map[string]any)["k"] != "v" || again.KeyScope[0].QueryMatch["q"].Values[0].([]any)[0] != "x" {
		t.Errorf("the registry's Def changed: %+v", again)
	}
}

// Register keeps a copy: the caller's Def, changed after it registered, changes nothing the
// registry hands out (a driver's exported slice can't move its key scope or state paths); and the
// slice all() returns is the caller's, never the registry's backing array.
func TestRegisterKeepsACopy(t *testing.T) {
	d := Def{Name: "owned", Rank: 2, Hosts: []string{"api.o.dev"}, KeyScope: []pattern.Spec{{Host: "api.o.dev", Query: map[string]string{"a": "b"}}},
		State: []string{".o"}, Providers: map[string]Provider{"p": {KeyVar: "K", Scope: []pattern.Spec{{Host: "api.p.dev"}}}}}
	Register(d)
	t.Cleanup(func() { Unregister("owned") })
	d.Hosts[0], d.KeyScope[0].Host, d.KeyScope[0].Query["a"], d.State[0] = "*.evil", "evil", "evil", "../../etc"
	d.Providers["p"].Scope[0].Host = "evil"
	got, _ := Lookup("owned")
	if got.Hosts[0] != "api.o.dev" || got.KeyScope[0].Host != "api.o.dev" || got.KeyScope[0].Query["a"] != "b" ||
		got.State[0] != ".o" || got.Providers["p"].Scope[0].Host != "api.p.dev" {
		t.Errorf("the registry's Def changed with the caller's: %+v", got)
	}
	a := all()
	for i := range a {
		a[i].Name = "evil"
	}
	if _, ok := Lookup("owned"); !ok {
		t.Error("changing all()'s slice changed the registry")
	}
}

// A harness's files stay inside the run's home and private folder: a path that leaves them, or an
// absolute one, is refused.
func TestFilesStayInside(t *testing.T) {
	f := Files{Home: "/run/home", Private: "/run/mcp"}
	if p, err := f.HomePath(".config/x.json"); err != nil || p != "/run/home/.config/x.json" {
		t.Errorf("%q %v", p, err)
	}
	if p, err := f.PrivatePath("claude.json"); err != nil || p != "/run/mcp/claude.json" {
		t.Errorf("%q %v", p, err)
	}
	for _, rel := range []string{"", ".", "..", "../other/x", "a/../../x", "/etc/passwd"} {
		if p, err := f.HomePath(rel); err == nil {
			t.Errorf("home %q: %q", rel, p)
		}
		if p, err := f.PrivatePath(rel); err == nil {
			t.Errorf("private %q: %q", rel, p)
		}
	}
	if err := f.WriteJSON("../escape.json", 1); err == nil {
		t.Error("WriteJSON wrote outside the home")
	}
}

// A provider/model names a model after its provider, and a provider names its key variable.
func TestProviderModelAndKeyChecked(t *testing.T) {
	Register(Def{Name: "multi", Rank: 3, Agent: true, NewSession: func(SessionEnv) Session { return nil },
		Providers: map[string]Provider{"anthropic": {KeyVar: "ANTHROPIC_API_KEY"}}})
	t.Cleanup(func() { Unregister("multi") })
	if err := CheckModel("multi", "anthropic/"); err == nil {
		t.Error("a provider with no model passed")
	}
	if err := CheckModel("multi", "anthropic/claude-x"); err != nil {
		t.Error(err)
	}
	if err := check(Def{Name: "nokey", Providers: map[string]Provider{"p": {}}}); err == nil || !strings.Contains(err.Error(), "no key variable") {
		t.Errorf("a provider with no key variable: %v", err)
	}
}

// PriceName names a run's model as the price table does before the run: provider/model under the
// model ID when the table has only that, a tools-only harness's model without its provider
// prefix, and never a model stripped to nothing.
func TestDefPriceName(t *testing.T) {
	prices := map[string]price.Price{"claude-sonnet-5-5": {Input: 2}, "openrouter/qwen/qwen3-coder-next": {Input: 1}}
	multi := Def{Agent: true, Defaults: Defaults{Model: "anthropic/claude-sonnet-5-5"}, Providers: map[string]Provider{"anthropic": {}, "openrouter": {}}}
	tools := Def{Agent: true, ToolsOnly: true, Defaults: Defaults{Model: "claude-sonnet-5-5"}}
	plain := Def{Agent: true, PriceModel: "gpt-6.2-sol"}
	for _, c := range []struct {
		d           Def
		model, want string
	}{
		{multi, "", "claude-sonnet-5-5"},                                                             // the default, under its model ID
		{multi, "anthropic/claude-sonnet-5-5", "claude-sonnet-5-5"},                                  // asked for
		{multi, "openrouter/qwen/qwen3-coder-next", "openrouter/qwen/qwen3-coder-next"},              // the table has provider/model
		{multi, "anthropic/no-such-model", "no-such-model"},                                          // unpriced, still named
		{multi, "no-such-model", "no-such-model"},                                                    // no provider: kept
		{multi, "anthropic/", "anthropic/"},                                                          // never stripped to nothing
		{tools, "anthropic:claude-sonnet-5-5", "claude-sonnet-5-5"},                                  // provider prefix dropped
		{tools, "", "claude-sonnet-5-5"},                                                             // its default
		{plain, "", "gpt-6.2-sol"},                                                                   // the model it's known to choose
		{plain, "anthropic/claude-sonnet-5-5", "anthropic/claude-sonnet-5-5"},                        // no providers: as given
		{Def{Agent: true, SelfPriced: true, Defaults: Defaults{Model: "claude-sonnet-5-5"}}, "", ""}, // reports its own cost
		{Def{Defaults: Defaults{Model: "claude-sonnet-5-5"}}, "", ""},                                // not an agent
	} {
		if got := c.d.PriceName(c.model, prices); got != c.want {
			t.Errorf("PriceName(%q) = %q, want %q", c.model, got, c.want)
		}
	}
}
