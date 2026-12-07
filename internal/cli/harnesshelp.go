package cli

import (
	"slices"
	"strings"

	"github.com/standardax/sax/internal/harness"
)

// The flags' help about harnesses is built from the registry (harness.Agents and each Def), so a
// new harness's defaults show without editing it.

// perHarness lists each agent harness's value, by rank, as "v for a, v2 for b and c", joining
// harnesses next to each other that have the same value.
func perHarness(value func(d harness.Def) string) string {
	type group struct {
		value string
		names []string
	}
	var gs []group
	for _, name := range harness.Agents() {
		d, _ := harness.Lookup(name)
		v := value(d)
		if n := len(gs); n > 0 && gs[n-1].value == v {
			gs[n-1].names = append(gs[n-1].names, name)
			continue
		}
		gs = append(gs, group{v, []string{name}})
	}
	parts := make([]string, len(gs))
	for i, g := range gs {
		parts[i] = g.value + " for " + joinAnd(g.names)
	}
	return joinAnd(parts)
}

// joinAnd is "a", "a and b", or "a, b and c".
func joinAnd(xs []string) string {
	if len(xs) <= 1 {
		return strings.Join(xs, "")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// modelHelp is -model's help: each harness's default model, its own choice where it has none, and
// how a model is named where that isn't plain.
func modelHelp() string {
	def := perHarness(func(d harness.Def) string {
		if d.Defaults.Model == "" {
			return harness.Of(d.Name).Title + "'s own choice"
		}
		return d.Defaults.Model
	})
	var naming []string
	var last string
	var names []string
	flush := func() {
		if len(names) > 0 {
			owners := make([]string, len(names))
			for i, n := range names {
				owners[i] = n + "'s"
			}
			naming = append(naming, joinAnd(owners)+" "+last)
		}
	}
	for _, name := range harness.Agents() {
		d, _ := harness.Lookup(name)
		if d.ModelNaming == "" {
			continue
		}
		if d.ModelNaming != last {
			flush()
			last, names = d.ModelNaming, nil
		}
		names = append(names, name)
	}
	flush()
	s := "the harness's model (default: sax.lock's, else " + def
	for _, n := range naming {
		s += "; " + n
	}
	return s + ")"
}

// keyEnvDefaults are the harnesses' default key variables: the model's provider's where it
// follows the model.
func keyEnvDefaults() string {
	return perHarness(func(d harness.Def) string {
		if d.KeyEnvFor != nil {
			return "the model's provider's"
		}
		return d.Defaults.KeyEnv
	})
}

// tokenPricedTitles are the harnesses that report tokens, not dollars, and so are priced by the
// price table: "Codex, agy, OpenCode, Pi, Cursor, chat".
func tokenPricedTitles() []string {
	var out []string
	for _, name := range harness.Agents() {
		if d, _ := harness.Lookup(name); !d.SelfPriced {
			out = append(out, harness.Of(name).Title)
		}
	}
	return out
}

// providerURLHelp is -provider-url's help: the harnesses with a provider at a base URL the run
// gives, and those providers' prefixes.
func providerURLHelp() string {
	var names, prefixes []string
	for _, name := range harness.Agents() {
		d, _ := harness.Lookup(name)
		has := false
		for pn, p := range d.Providers {
			if p.Compatible == "" {
				continue
			}
			has = true
			if !slices.Contains(prefixes, pn+"/") {
				prefixes = append(prefixes, pn+"/")
			}
		}
		if has {
			names = append(names, name)
		}
	}
	slices.Sort(prefixes)
	or := strings.Join(prefixes, " or ")
	if len(prefixes) > 2 {
		or = strings.Join(prefixes[:len(prefixes)-1], ", ") + " or " + prefixes[len(prefixes)-1]
	}
	return "for " + joinAnd(names) + " on an " + or + " model: the API's https base URL"
}
