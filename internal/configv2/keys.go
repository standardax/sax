package configv2

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// flowKind is a key's flow as written: "static" (left out, or "static"), "signing", "mcp_oauth",
// "client_credentials", "auth_code", "device_code", or "" for one the v1 loader refuses.
func flowKind(f *Node) string {
	if f == nil {
		return "static"
	}
	if f.Kind == String {
		switch f.Str {
		case "static", "signing", "mcp_oauth":
			return f.Str
		}
		return ""
	}
	if f.Kind == Map && len(f.Keys) == 1 {
		switch k := f.Keys[0]; k {
		case "client_credentials", "auth_code", "device_code":
			return k
		}
	}
	return ""
}

// foldName is a name as the client-secret test reads it: lowercase letters and digits only
// (ACME_CLIENT_SECRET, clientSecret and client-secret all read "clientsecret").
func foldName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// clientSecretName is the first of names that reads as an OAuth client secret, "" for none.
func clientSecretName(names ...string) string {
	for _, n := range names {
		if strings.Contains(foldName(n), "clientsecret") {
			return n
		}
	}
	return ""
}

// keyFlowFix is V-KEY-FLOW's fix: the client-credentials form, or flow: static as the way out.
const keyFlowFix = "declare the client ID and secret as two parts of one key with flow: {client_credentials: {token_url: host/path}} " +
	"(sax help config, \"OAuth client credentials\"); if the API takes them as they are on every request, write flow: static"

// keyChecks refuses, at the key's own lines, the shapes of a keys: entry a run refuses or can't use: a part with no
// placement, an agent_env that names no part (or is written variable to part), an agent key that gives the agent
// nothing, and a key that reads as an OAuth client secret with no flow. It also takes a client_credentials
// token_url written as an https:// URL, as host/path. c is the key's expansion.
func (e *expander) keyChecks(k *Node, name, role string, c *obj) {
	flow := k.Get("flow")
	kind := flowKind(flow)
	if kind == "client_credentials" {
		e.tokenURLWithScheme(flow.Get("client_credentials"), c)
	}
	sec := k.Get("secrets")
	if sec == nil || sec.Kind != Map || len(sec.Keys) == 0 {
		return // a key setup steps issue: its parts come at run time
	}
	parts := sec.Keys
	isPart := func(p string) bool { return slices.Contains(parts, p) }

	ae := k.Get("agent_env")
	var vars []string
	for _, v := range ae.keysOrNil() {
		val := text(ae.Get(v))
		vars = append(vars, val)
		switch {
		case isPart(v):
		case isPart(val):
			vars[len(vars)-1] = v
			e.d.errAt(ae.Get(v), "V-KEY", fmt.Sprintf("the key %s's agent_env is written the wrong way round: %s: %s maps a variable to a part", name, v, val),
				fmt.Sprintf("agent_env maps each part to the variable the agent reads: write %s: %s", val, v))
		default:
			e.d.errAt(ae.Get(v), "V-KEY", fmt.Sprintf("the key %s's agent_env names %s, which isn't one of its secrets (%s)", name, v, strings.Join(parts, ", ")),
				"agent_env maps each part of secrets to the variable the agent reads: {part: ACME_VARIABLE}")
		}
	}
	if role == "agent" && kind != "mcp_oauth" && ae == nil && k.Get("agent_template") == nil {
		e.d.errAt(k, "V-KEY", fmt.Sprintf("the key %s gives the agent nothing: secrets names where sax reads its parts, and no agent_env names the variables the agent reads", name),
			fmt.Sprintf("add agent_env: {%s: ACME_VARIABLE} for each part the agent uses", parts[0]))
	}

	pl := k.Get("placement")
	switch kind {
	case "signing", "mcp_oauth":
		if pl != nil {
			e.d.errAt(pl, "V-PLACEMENT", fmt.Sprintf("the key %s's flow (%s) is never swapped by a placement", name, kind), "drop placement")
		}
	case "":
	default:
		for _, p := range parts {
			if len(texts(pl.Get(p))) > 0 {
				continue
			}
			e.d.errAt(cmpNode(pl, sec), "V-PLACEMENT", fmt.Sprintf("the key %s's part %s has no placement: sax swaps its real value in only where placement says it goes, so every run is refused", name, p),
				placementFix(kind, p))
		}
		for _, p := range pl.keysOrNil() {
			if !isPart(p) {
				e.d.errAt(pl.Get(p), "V-PLACEMENT", fmt.Sprintf("the key %s's placement names %s, which isn't one of its secrets (%s)", name, p, strings.Join(parts, ", ")),
					"name a part of secrets, or drop the entry")
			}
		}
	}

	// Only an agent's key: a host key's values never reach the agent, nor would a token issued for them.
	if role == "agent" && kind == "static" && !(flow != nil && flow.Kind == String) {
		// Names and references only: a pasted value is V-SECRET's, never quoted here.
		var refs []string
		for _, p := range parts {
			if isSecretRef(sec.Get(p)) {
				refs = append(refs, text(sec.Get(p)))
			}
		}
		named := slices.DeleteFunc(slices.Clone(vars), func(v string) bool { return !envNameRE.MatchString(v) })
		if n := clientSecretName(append(append(append([]string{name}, parts...), named...), refs...)...); n != "" {
			e.d.errAt(k, "V-KEY-FLOW", fmt.Sprintf("the key %s reads as an OAuth client secret (%s) and declares no flow: a token the vendor issues for it would reach the agent real, or broken where it holds the client ID", name, n),
				keyFlowFix)
		}
	}
}

// cmpNode is a if it's there, else b: where a finding about a missing entry points.
func cmpNode(a, b *Node) *Node {
	if a != nil {
		return a
	}
	return b
}

// placementFix is V-PLACEMENT's fix for a part with none, by the key's flow.
func placementFix(kind, part string) string {
	if kind == "client_credentials" {
		if strings.Contains(foldName(part), "secret") {
			return fmt.Sprintf("add placement: {%s: [basic:password, body:client_secret]}: the token request sends the secret as the basic-auth password, or as the form's client_secret", part)
		}
		return fmt.Sprintf("add placement: {%s: [basic:user, body:client_id]}: the token request sends the client ID as the basic-auth user, or as the form's client_id", part)
	}
	return fmt.Sprintf("add placement: {%s: ['header:Authorization']} (or basic:user, basic:password, header:<Name>, query:<key>, body:<field>)", part)
}

// tokenURLWithScheme takes a client_credentials token_url written as an https:// URL (alone, or a list of one): the
// expansion writes it as host/path, the form every pattern takes. Anything else is left for the loader to refuse.
func (e *expander) tokenURLWithScheme(cc *Node, c *obj) {
	tu := cc.Get("token_url")
	if tu != nil && tu.Kind == List && len(tu.Items) == 1 {
		tu = tu.Items[0]
	}
	s := text(tu)
	if !strings.HasPrefix(s, "https://") {
		return
	}
	// One exact endpoint: a path past the host, nothing a pattern reads as a wildcard or a parameter.
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(s, "#*{}") || strings.Trim(u.EscapedPath(), "/") == "" {
		return
	}
	f, _ := c.get("flow").(*obj)
	if f == nil {
		return
	}
	if cco, _ := f.get("client_credentials").(*obj); cco != nil {
		cco.set("token_url", strings.ToLower(u.Host)+u.EscapedPath())
	}
}

// apiFlowCheck refuses api's key when it reads as an OAuth client secret: api has no flow, so the fix is keys:.
func (e *expander) apiFlowCheck(a *Node) {
	if _, where, ok := strings.Cut(text(a.Get("auth")), ":"); ok && clientSecretName(where) != "" {
		return // sent in a header or query named for it (X-Client-Secret): a static key by the vendor's own design
	}
	var names []string // names and references only: a pasted value is never quoted here
	if k := a.Get("key"); k != nil && envNameRE.MatchString(text(k)) {
		names = append(names, text(k))
	}
	if isSecretRef(a.Get("secret")) {
		names = append(names, text(a.Get("secret")))
	}
	if n := clientSecretName(names...); n != "" {
		e.d.errAt(a.Get("key"), "V-KEY-FLOW", fmt.Sprintf("api's key reads as an OAuth client secret (%s), and api's key is always sent as it is: a token the vendor issues for it would reach the agent real, or broken where it holds the client ID", n),
			"move it to keys: as one key with the client ID and secret as two parts and flow: {client_credentials: {token_url: host/path}} (sax help config, \"OAuth client credentials\"), "+
				"or with flow: static if the API takes it as it is on every request; then leave key, secret and class out of api")
	}
}
