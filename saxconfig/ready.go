package saxconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/ready"
)

// Keyless readiness in a config: a credential's declared refusals, and a case's ready.

// readRefusals reads a credential's "refusals" (ready.Refusal each), every key known, and reports
// each refusal's problems where it's written: one outside the credential's scope or token URL, in a
// placement the credential never takes, with no why (ready.Refusal.ValidateFor).
func (l *loader) readRefusals(n *node, c sax.Credential) []ready.Refusal {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of refusals, not %s", n.what())
		return nil
	}
	if len(n.arr) > ready.MaxRefusals {
		l.bad(n.path, "at most %d refusals a credential: declare the answers the product's docs or recorded attempts show", ready.MaxRefusals)
		return nil
	}
	var out []ready.Refusal
	var at []string
	for _, rn := range n.arr {
		if !l.object(rn, "refusal") {
			continue
		}
		var r ready.Refusal
		if err := json.Unmarshal(rn.raw(), &r); err != nil {
			l.bad(rn.path, "%s", jsonProblem(err))
			continue
		}
		out = append(out, r)
		at = append(at, rn.path)
	}
	if len(out) == 0 {
		return nil
	}
	c.Refusals = out
	probs := saxhook.RefusalProblems(c)
	for i := range out {
		for _, m := range probs[i] {
			l.bad(at[i], "%s", m)
		}
	}
	return out
}

// readReady reads case cn's "ready": false (c.ReadyOff), or a declaration (c.Ready) whose problems
// are reported at it. Either needs a key the agent is given (readiness reads a key's refusal): one on
// a case whose world has no credential with a scope, or whose drive gives the agent none, is an error.
func (l *loader) readReady(cn *node, c *sax.Case) {
	n := cn.get("ready")
	if n == nil {
		return
	}
	givesNone := false
	if g := cn.get("drive").get("start").get("give"); g != nil && g.kind == 'a' && len(g.arr) == 0 {
		givesNone = true
	}
	if givesNone || !slices.ContainsFunc(c.World.Credentials, func(cr sax.Credential) bool { return len(cr.Scope) > 0 }) {
		l.bad(n.path, "ready is for a case that gives the agent a key: this case gives it none with a scope")
		return
	}
	switch {
	case n.kind == 'b' && !n.b:
		c.ReadyOff = true
		return
	case n.kind != 'o':
		l.bad(n.path, "ready: want false (no readiness for this case) or an object of what it declares, not %s", n.what())
		return
	}
	ok := l.object(n, "case ready")
	if r := n.get("request"); r != nil && l.object(r, "ready request") {
		if cl := r.get("client"); cl != nil {
			ok = l.object(cl, "ready client") && ok
		}
	} else if r != nil {
		ok = false
	}
	if !ok {
		return
	}
	var e ready.Expect
	if err := json.Unmarshal(n.raw(), &e); err != nil {
		l.bad(n.path, "%s", jsonProblem(err))
		return
	}
	if err := e.Validate(); err != nil {
		for _, m := range strings.Split(err.Error(), "\n") {
			l.bad(n.path, "ready: %s", m)
		}
		return
	}
	if c.KeyOptional || c.Local {
		l.warn(n.path, "a key_optional or local case gets no readiness, so its ready declaration is never read")
	}
	c.Ready = &e
}

// jsonProblem is a decoding error in a config's words.
func jsonProblem(err error) string {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Sprintf("%s: want %s, not %s", te.Field, te.Type, te.Value)
	}
	return err.Error()
}
