// What a run refuses before it starts: what this build or the harness can't provide, and Live credentials not asked for.

package sax

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/secrets"
)

// supportedFor refuses a case that uses what this build can't provide yet, or what the harness
// can't give its agent (harnessUnsupported, chat.go; "" for no harness's), before anything starts.
// Offline validate reports the same (unsupportedFindings, harnessFindings).
func supportedFor(c Case, harness string) error {
	if missing := unsupported(c); len(missing) > 0 {
		return fmt.Errorf("this build doesn't support %s yet", strings.Join(missing, ", "))
	}
	return harnessRefusal(c, harness)
}

// unsupported lists what a case uses that this build can't provide or enforce: refusing it is
// better than silently ignoring it.
func unsupported(c Case) []string {
	w := c.World
	missing := personUnsupported(w)
	for _, cr := range worldCredentials(w) {
		switch cr.Flow.(type) {
		case nil, StaticKey, ClientCredentials, Signing, AuthCode, DeviceCode, MCPOAuth: // the person's flows: personUnsupported
		default:
			missing = append(missing, fmt.Sprintf("the %T flow (credential %s)", cr.Flow, cr.Name))
		}
		for _, part := range slices.Sorted(maps.Keys(cr.Secrets)) {
			var refused *secrets.RefusedError
			if errors.As(secrets.Check(cr.Secrets[part]), &refused) {
				missing = append(missing, fmt.Sprintf("%s (credential %s)", refused.Error(), cr.Name))
			}
		}
	}
	for _, g := range w.Guards {
		if why := guardUnsupported(g); why != "" {
			missing = append(missing, why)
		}
	}
	return append(missing, patternsUnsupported(c)...)
}

// patternsUnsupported lists the patterns, other than guards' (compileGuard), whose query
// conditions the proxy can't run (Pattern.proxyQueryErr): a matcher outside its subset, or a ref,
// which only a guard's patterns resolve.
func patternsUnsupported(c Case) []string {
	var out []string
	check := func(where string, p Pattern) {
		if err := p.proxyQueryErr(false); err != nil {
			out = append(out, fmt.Sprintf("%s: %v", where, err))
		}
	}
	for _, cr := range worldCredentials(c.World) {
		for _, p := range cr.Scope {
			check("credential "+cr.Name+"'s Scope", p)
		}
		if f, ok := cr.Flow.(ClientCredentials); ok {
			check("credential "+cr.Name+"'s TokenURL", f.TokenURL)
		}
	}
	for i, ch := range c.Limits.Charges {
		check(fmt.Sprintf("Limits.Charges[%d]", i), ch.To)
	}
	if c.World.Person != nil {
		for _, p := range c.World.Person.ApproveLinks {
			check("the person's ApproveLinks", p)
		}
	}
	return out
}

// guardUnsupported says what part of g this build can't enforce, or "". Enforcing only part of a
// guard could let through a request the case meant to block, so such a guard is refused whole.
// A guard named like one of sax's refusal kinds ("vendor spend cap", "ambiguous query"…) is
// refused too: a record before schema version 3 kept refusals in Blocked, and reads them back as
// refusals by name, so such a guard's blocks would read as sax's refusals.
func guardUnsupported(g Guard) string {
	if slices.Contains(rec.RefusedKinds, g.name) {
		return fmt.Sprintf("a guard named %q, as sax names one of its own refusals: rename the guard", g.name)
	}
	if _, err := compileGuard(g, nil); err != nil {
		if g.server != "" || len(g.tools) > 0 || len(g.args) > 0 {
			return fmt.Sprintf("BlockTool (guard %q): %v", g.name, err)
		}
		return fmt.Sprintf("a guard condition the proxy can't evaluate (guard %q: %v)", g.name, err)
	}
	return ""
}

// liveAllowed refuses a case with Live credentials (real money or real data) unless the run was
// asked for with -allow-live.
func liveAllowed(c Case, live bool) error {
	names := liveCredentials(c)
	if len(names) == 0 || live {
		return nil
	}
	return fmt.Errorf("the credentials %s are Live (real money or real data): run with -allow-live to use them", strings.Join(names, ", "))
}

// liveCredentials names the case's Live credentials.
func liveCredentials(c Case) []string {
	var names []string
	for _, cr := range worldCredentials(c.World) {
		if cr.Live {
			names = append(names, cr.Name)
		}
	}
	return names
}

// unsupportedFindings are validate's findings for what supported would refuse.
func unsupportedFindings(c Case) []string {
	var out []string
	for _, m := range unsupported(c) {
		out = append(out, fmt.Sprintf("%s: uses %s, which this build doesn't support yet: a run refuses it", c.ID, m))
	}
	return out
}
