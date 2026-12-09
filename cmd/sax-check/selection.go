package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/secrets"
)

// defaultHarnessList is the agents sax-check runs when -harness isn't given (each whose key is
// set), as -harness writes them.
const defaultHarnessList = "claude-code,codex,agy"

// defaultHarnesses is defaultHarnessList's names.
var defaultHarnesses = strings.Split(defaultHarnessList, ",")

// Selection is which harnesses a sax-check run chose, and why: saved in report.json and named in
// the estimate and the report's header.
type Selection struct {
	// Source is "-harness" (the flag chose them) or "default" (each default harness whose key is
	// set, or that -harness-key-env or -model names).
	Source    string           `json:"source"`
	Harnesses []string         `json:"harnesses"`
	Skipped   []SkippedHarness `json:"skipped,omitempty"`
}

// SkippedHarness is a default harness left out because its key isn't set.
type SkippedHarness struct {
	Harness string `json:"harness"`
	Why     string `json:"why"` // "GEMINI_API_KEY isn't set": a variable's name, never a value
}

// harnessKeyEnv is the variable holding harness h's key: -harness-key-env's, else the harness's
// own for its model (-model's, else sax.lock's). envPrecheck and selectHarnesses both use it, so
// they never disagree about which variable a harness needs.
func harnessKeyEnv(h string, models, keys map[string]string, lock lockFile) string {
	if v := keys[h]; v != "" {
		return v
	}
	return harness.KeyEnv(h, cmp.Or(models[h], lock.Harnesses[h].Model))
}

// selectHarnesses chooses the harnesses an agent run uses. -harness given: exactly those (a
// listed harness whose key isn't set fails env-precheck). Not given: each default harness whose
// key variable is set, or that -harness-key-env or -model names (asked for by name, so its
// missing key fails env-precheck rather than being skipped); the others are skipped. With none
// left it's an error naming each missing variable. Only whether a variable is set is read, never
// its value; a variable that merely exists in the environment never adds a harness that isn't a
// default one. -static-only and -report choose nothing.
func selectHarnesses(o options, suiteDir string, getenv func(string) string) (Selection, error) {
	if o.harnessSet {
		return Selection{Source: "-harness", Harnesses: splitHarnesses(o.harness)}, nil
	}
	sel := Selection{Source: "default", Harnesses: []string{}}
	if o.staticOnly || o.reportOnly {
		sel.Harnesses = splitHarnesses(o.harness)
		return sel, nil
	}
	lock := readLock(suiteDir)
	var missing []string
	for _, h := range defaultHarnesses {
		_, named := o.harnessKeys[h]
		_, modeled := o.models[h]
		v := harnessKeyEnv(h, o.models, o.harnessKeys, lock)
		if getenv(v) != "" || named || modeled {
			sel.Harnesses = append(sel.Harnesses, h)
			continue
		}
		why := secrets.Shown(v) + " isn't set"
		sel.Skipped = append(sel.Skipped, SkippedHarness{Harness: h, Why: why})
		missing = append(missing, fmt.Sprintf("%s (%s)", secrets.Shown(v), h))
	}
	if len(sel.Harnesses) == 0 {
		return sel, errors.New("sax-check: no default harness has its key: set " + strings.Join(missing, ", ") +
			", or pass -harness to choose harnesses (with -estimate-only, -harness " + defaultHarnessList + " estimates them all without keys)")
	}
	return sel, nil
}

// warnSkipped prints one line for each skipped harness.
func (s Selection) warnSkipped(stderr io.Writer) {
	for _, sk := range s.Skipped {
		fmt.Fprintf(stderr, "sax-check: skipping %s: %s (pass -harness to choose harnesses)\n", sk.Harness, sk.Why)
	}
}

// line is the selection as the estimate and the report's header name it: "harnesses: claude-code
// (skipped agy: GEMINI_API_KEY isn't set)". clean makes each text one line (a report read back
// from disk).
func (s Selection) line(clean func(string) string) string {
	hs := make([]string, len(s.Harnesses))
	for i, h := range s.Harnesses {
		hs[i] = clean(h)
	}
	out := "harnesses: " + cmp.Or(strings.Join(hs, ", "), "none")
	if len(s.Skipped) > 0 {
		var sk []string
		for _, x := range s.Skipped {
			sk = append(sk, clean(x.Harness)+": "+clean(x.Why))
		}
		out += " (skipped " + strings.Join(sk, "; ") + ")"
	}
	return out
}

// checkKeyEntries refuses a -harness-key-env entry for a harness that won't run (exit 2): a key
// configured for a harness -harness doesn't list, or, without -harness, for one that isn't a
// default. A variable merely set in the environment is never such an entry. An entry naming no
// harness sax runs isn't echoed: it may be a pasted key.
func checkKeyEntries(o options) error {
	listed := splitHarnesses(o.harness)
	for h := range o.harnessKeys {
		if _, ok := harness.CLI(h); !ok {
			return fmt.Errorf("-harness-key-env: an entry (%d characters, not shown) names no agent harness sax runs: %s", len(h), harness.AgentList())
		}
	}
	var names []string
	for h := range o.harnessKeys {
		names = append(names, h)
	}
	slices.Sort(names)
	for _, h := range names {
		if slices.Contains(listed, h) {
			continue
		}
		if o.harnessSet {
			return fmt.Errorf("-harness-key-env sets %s's key variable, but %s isn't in -harness (%s): add %s to -harness, or remove its -harness-key-env entry", h, h, o.harness, h)
		}
		return fmt.Errorf("-harness-key-env sets %s's key variable, but %s isn't one of sax-check's default harnesses (%s): pass -harness with %s in it, or remove its -harness-key-env entry", h, h, defaultHarnessList, h)
	}
	return nil
}

// harnessesLine is sel's line, or with no selection the harnesses alone.
func harnessesLine(sel *Selection, harnesses []string) string {
	if sel == nil {
		sel = &Selection{Harnesses: harnesses}
	}
	return sel.line(func(s string) string { return s })
}
