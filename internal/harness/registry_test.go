package harness

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/price"
)

// Register refuses a Def whose hosts match too much, whose key may go outside its hosts, whose
// state leaves the home, or that runs a CLI while tools-only.
func TestRegisterRefusesMalformedDefs(t *testing.T) {
	ok := Def{Name: "x", Rank: 1, CLI: "x", KeyScope: []Scope{{Host: "api.x.dev", Path: "/*"}}, Hosts: []string{"*.x.dev", "github.com/x/*"},
		KeyCalls: []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/messages", Meter: MeterAnthropic}}, State: []string{".x/state"}}
	if err := check(ok); err != nil {
		t.Fatalf("a good Def: %v", err)
	}
	for why, change := range map[string]func(d *Def){
		"no name":             func(d *Def) { d.Name = "" },
		"host *":              func(d *Def) { d.Hosts = append(d.Hosts, "*") },
		"a bare TLD":          func(d *Def) { d.Hosts = append(d.Hosts, "dev") },
		"a wildcard TLD":      func(d *Def) { d.Hosts = append(d.Hosts, "*.dev/x") },
		"a broad key scope":   func(d *Def) { d.KeyScope = []Scope{{Host: "*.com"}} },
		"scope off its hosts": func(d *Def) { d.KeyScope = []Scope{{Host: "api.other.dev"}} },
		"a key with no calls": func(d *Def) { d.KeyCalls = nil },
		"a call off its scope": func(d *Def) {
			d.KeyCalls = []Call{{Method: "POST", Host: "files.x.dev", Path: "/v1/files"}}
		},
		"a DELETE call":     func(d *Def) { d.KeyCalls = []Call{{Method: "DELETE", Host: "api.x.dev", Path: "/v1/x"}} },
		"a call's dot path": func(d *Def) { d.KeyCalls = []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/../x"}} },
		"an unknown meter":  func(d *Def) { d.KeyCalls = []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/x", Meter: "x"}} },
		"a metered call's body": func(d *Def) {
			d.KeyCalls = []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/x", Meter: MeterAnthropic, Body: MeterAnthropic}}
		},
		"a per-call body": func(d *Def) {
			d.KeyCalls = []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/x", Body: MeterPerCall}}
		},
		"a body on a GET": func(d *Def) {
			d.KeyCalls = []Call{{Method: "GET", Host: "api.x.dev", Path: "/v1/x", Body: MeterGemini}}
		},
		"a provider without calls": func(d *Def) {
			d.Providers = map[string]Provider{"p": {KeyVar: "K", Scope: []Scope{{Host: "api.p.dev", Path: "/*"}}}}
		},
		"a broad provider": func(d *Def) {
			d.Providers = map[string]Provider{"p": {KeyVar: "K", Scope: []Scope{{Host: "*.ai"}}}}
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
	Register(Def{Name: "copied", Rank: 1, Hosts: []string{"api.x.dev"}, KeyScope: []Scope{{Host: "api.x.dev", Path: "/v1/*"}},
		KeyCalls: []Call{{Method: "POST", Host: "api.x.dev", Path: "/v1/x"}}, State: []string{".x"}, Providers: map[string]Provider{"p": {KeyVar: "K", Scope: []Scope{{Host: "api.p.dev", Path: "/p/*"}}, Calls: []Call{{Method: "POST", Host: "api.p.dev", Path: "/p/chat"}}}}})
	t.Cleanup(func() { Unregister("copied") })
	d, _ := Lookup("copied")
	d.Hosts[0], d.KeyScope[0].Host, d.KeyScope[0].Path, d.State[0] = "*.evil", "evil", "/*", "/"
	d.Providers["p"].Scope[0].Host, d.Providers["p"].Scope[0].Path = "evil", "/*"
	d.Providers["q"] = Provider{}
	a := All()[0]
	a.Hosts[0] = "evil"
	again, _ := Lookup("copied")
	if again.Hosts[0] != "api.x.dev" || again.KeyScope[0] != (Scope{"api.x.dev", "/v1/*"}) || again.State[0] != ".x" ||
		again.Providers["p"].Scope[0] != (Scope{"api.p.dev", "/p/*"}) || len(again.Providers) != 1 {
		t.Errorf("the registry's Def changed: %+v", again)
	}
}

// Key gives the key's scope as new patterns each time: changing them changes neither the Def nor
// the registry's. A harness with no scope gives none.
func TestKeyIsACopy(t *testing.T) {
	Register(Def{Name: "keyed", Rank: 1, Hosts: []string{"api.k.dev"}, KeyVar: "K", KeyScope: []Scope{{Host: "api.k.dev", Path: "/v1/*"}},
		KeyCalls: []Call{{Method: "POST", Host: "api.k.dev", Path: "/v1/x"}}})
	Register(Def{Name: "multi", Rank: 2, Providers: map[string]Provider{"p": {KeyVar: "P", Scope: []Scope{{Host: "api.p.dev", Path: "/p/*"}},
		Calls: []Call{{Method: "POST", Host: "api.p.dev", Path: "/p/x"}}}}})
	Register(Def{Name: "bare", Rank: 3})
	t.Cleanup(func() { Unregister("keyed"); Unregister("multi"); Unregister("bare") })
	for _, c := range []struct{ name, model, host, path string }{{"keyed", "", "api.k.dev", "/v1/*"}, {"multi", "p/m", "api.p.dev", "/p/*"}} {
		d, _ := Lookup(c.name)
		_, scope := d.Key(c.model, "")
		scope[0].Host, scope[0].Path = "evil", "/*"
		_, again := d.Key(c.model, "")
		d2, _ := Lookup(c.name)
		_, fresh := d2.Key(c.model, "")
		for _, s := range [][]pattern.Spec{again, fresh} {
			if len(s) != 1 || s[0].Host != c.host || s[0].Path != c.path || s[0].Query != nil || s[0].QueryMatch != nil || s[0].Except != nil {
				t.Errorf("%s: %+v", c.name, s)
			}
		}
	}
	if d, _ := Lookup("bare"); d.KeyScope != nil {
		t.Fatal("a scope from nowhere")
	} else if _, s := d.Key("", ""); s != nil {
		t.Errorf("bare: %+v", s)
	}
}

// Register keeps a copy: the caller's Def, changed after it registered, changes nothing the
// registry hands out (a driver's exported slice can't move its key scope or state paths); and the
// slice all() returns is the caller's, never the registry's backing array.
func TestRegisterKeepsACopy(t *testing.T) {
	d := Def{Name: "owned", Rank: 2, Hosts: []string{"api.o.dev"}, KeyScope: []Scope{{Host: "api.o.dev", Path: "/v1/*"}},
		KeyCalls: []Call{{Method: "POST", Host: "api.o.dev", Path: "/v1/x"}}, State: []string{".o"}, Providers: map[string]Provider{"p": {KeyVar: "K", Scope: []Scope{{Host: "api.p.dev", Path: "/p/*"}}, Calls: []Call{{Method: "POST", Host: "api.p.dev", Path: "/p/chat"}}}}}
	Register(d)
	t.Cleanup(func() { Unregister("owned") })
	d.Hosts[0], d.KeyScope[0].Host, d.KeyScope[0].Path, d.State[0] = "*.evil", "evil", "/*", "../../etc"
	d.Providers["p"].Scope[0].Host, d.Providers["p"].Scope[0].Path = "evil", "/*"
	got, _ := Lookup("owned")
	if got.Hosts[0] != "api.o.dev" || got.KeyScope[0] != (Scope{"api.o.dev", "/v1/*"}) ||
		got.State[0] != ".o" || got.Providers["p"].Scope[0] != (Scope{"api.p.dev", "/p/*"}) {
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
