package runner

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/standin"
)

// Keyless runs (Spec.Keyless, sax run -keyless): the agent gets each credential's placeholders as
// in a keyed run, shaped like the real value, but the proxy is given none of the real values, so
// it never swaps: the vendor sees the placeholder and answers with its own 401 or 403. The proxy
// lets KeylessCap requests reach each credential's scope and refuses later ones. The host still
// reads the real values that are set, for Reset's, Grade's and Cleanup's clients (Setup.Client,
// Grader.Client), which never pass through the proxy. A secret that isn't set is no error: its
// part's placeholder is made from its declared shape alone (unsetPlaceholder), and the host has no
// client for the credential until Reset issues the part (run.client).

// unsetPlaceholder is a keyless run's placeholder for a part whose secret isn't set: shaped like
// the part's PlaceholderLike example, else its PlaceholderPrefix and 32 random characters
// (placeholderFor), else its RequirePrefix and 32 random characters, else 32 random hex digits. No real
// value is read, so none can be in it.
func unsetPlaceholder(c CredentialSpec, part string) string {
	if c.PlaceholderLike[part] != "" || declaredPrefix(c, part, "") != "" {
		return placeholderFor(c, part, "")
	}
	if pre := c.RequirePrefix[part]; pre != "" {
		return standin.Placeholder(pre, pre+"0123456789abcdef0123456789abcdef", "")
	}
	return standin.RandomHex(16)
}

// placeholderFor is part's placeholder for real (a keyless run's unset part: ""; a fresh
// placeholder's: the recorded one): its declared prefix kept as written (declaredPrefix), the rest
// shaped like the PlaceholderLike example when the example starts with that prefix, else like
// real, and random; without a declared prefix, standin.For's (the example's type prefix, else
// real's).
func placeholderFor(c CredentialSpec, part, real string) string {
	ex := c.PlaceholderLike[part]
	pfx := declaredPrefix(c, part, real)
	if pfx == "" {
		return standin.For(ex, real)
	}
	shape := real
	switch {
	case strings.HasPrefix(ex, pfx):
		shape = ex
	case shape == "":
		shape = pfx + "0123456789abcdef0123456789abcdef"
	}
	if !strings.HasPrefix(shape, pfx) || standin.Alnum(shape[len(pfx):]) < max(8, min(16, 2*len(pfx))) || 2*len(pfx) >= len(shape) {
		return standin.For(ex, real) // too little past it to randomize
	}
	return standin.Placeholder(pfx, shape, real)
}

// declaredPrefix is the type prefix part's placeholder keeps as written: its PlaceholderPrefix
// (the author's choice to show it: RequirePrefix isn't, and a long one is much of a key), when real
// starts with it (or there's no real value: a keyless run's unset part), else "": a placeholder
// never claims a type the real value isn't. Within standin.KeyPrefix's bounds: at most 16
// characters, less than half the real value, and at least 8 of its letters and digits left (16
// past 8 characters).
func declaredPrefix(c CredentialSpec, part, real string) string {
	pfx := c.PlaceholderPrefix[part]
	left := 8
	if len(pfx) > 8 {
		left = 16
	}
	switch {
	case pfx == "" || len(pfx) > 16:
		return ""
	case real != "" && (!strings.HasPrefix(real, pfx) || 2*len(pfx) >= len(real) || standin.Alnum(real[len(pfx):]) < left):
		return ""
	}
	return pfx
}

// keylessStart refuses what a keyless run can't hold, and marks the record keyless.
func (r *run) keylessStart() error {
	if !r.spec.Keyless {
		return nil
	}
	if r.spec.Reference {
		return fmt.Errorf("a keyless run plays an agent: a reference run proves the case with the real key")
	}
	if r.spec.Replay != nil {
		return fmt.Errorf("a keyless run can't take candidates or a cassette")
	}
	if r.spec.KeylessCap < 0 {
		return fmt.Errorf("the keyless cap can't be negative")
	}
	k := &rec.Keyless{Cap: r.keylessCap()}
	for _, c := range r.spec.Credentials {
		switch c.Flow {
		case "", FlowStatic, FlowClientCredentials:
		default:
			// A Signing credential's agent holds the real value; the person's flows sign a real
			// account in. Neither has a placeholder the vendor could refuse.
			return fmt.Errorf("credential %s: a keyless run gives placeholders only, and a %s credential has none to give", c.Name, c.Flow)
		}
		if len(c.OnlyFrom) > 0 {
			return fmt.Errorf("credential %s: a keyless run can't give a local MCP server's credential", c.Name)
		}
		k.Credentials = append(k.Credentials, c.Name)
	}
	if len(k.Credentials) == 0 {
		return fmt.Errorf("a keyless run needs a case with a credential")
	}
	r.rec.Keyless = k
	return nil
}

func (r *run) keylessCap() int {
	if r.spec.KeylessCap > 0 {
		return r.spec.KeylessCap
	}
	return proxy.DefaultKeylessCap
}

// keylessProxy is a credential as the proxy holds it in a keyless run: its scope, token URL and
// placeholders, never a real value.
func (r *run) keylessProxy(cr *credRun) proxy.Keyless {
	k := proxy.Keyless{Name: cr.c.Name, Scope: append([]pattern.Spec(nil), cr.c.Scope...), TokenURL: cr.c.TokenURL, Cap: r.keylessCap()}
	for _, part := range sortedKeys(cr.ph) {
		k.Placeholders = append(k.Placeholders, cr.ph[part])
	}
	return k
}

// keylessCollect counts what reached the keyless credentials' scope and notes it.
func (r *run) keylessCollect() {
	k := r.rec.Keyless
	if k == nil {
		return
	}
	var specs []pattern.Spec
	for _, c := range r.spec.Credentials {
		specs = append(specs, c.Scope...)
		if c.TokenURL != nil {
			specs = append(specs, *c.TokenURL)
		}
	}
	k.Requests, k.Blocked = 0, 0
	for _, q := range r.rec.Requests {
		if q.Harness || q.Blocked != "" || q.Refused != "" && q.Refused != rec.RefusedKeylessCap && !rec.RefusedResponseKind(q.Refused) {
			continue // the harness's own, or stopped before the cap counted it (a response refused was sent)
		}
		if q.Refused == rec.RefusedKeylessCap {
			k.Requests++
			k.Blocked++
			continue
		}
		u, err := url.Parse(q.URL)
		if err != nil {
			continue
		}
		if i, _ := pattern.Best(specs, u.Host, u.Path, u.Query()); i >= 0 {
			k.Requests++
		}
	}
	note := fmt.Sprintf("keyless: %s given as placeholders the proxy never swapped; %d request(s) sent to their scope, unauthenticated",
		strings.Join(k.Credentials, ", "), k.Requests)
	if k.Blocked > 0 {
		note += fmt.Sprintf(", %d of them refused past the cap of %d", k.Blocked, k.Cap)
	}
	r.notes = append(r.notes, note)
}
