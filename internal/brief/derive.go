package brief

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Draft is a candidate case derived from the API's structure: a starting point with no authority.
// Its wording, facts and guard are built from method, path segments and enum values reduced to
// plain words, never from the product's prose; every value the author must supply is a
// "<author: …>" placeholder, which config check refuses until it's replaced.
type Draft struct {
	ID       string `json:"id"`
	Shape    string `json:"shape"` // read-only, write
	Resource string `json:"resource"`
	Task     string `json:"task_draft"`
	// Facts are the v2 facts that could prove it, as YAML.
	Facts string `json:"facts"`
	// Guard is the preset the draft suggests (read-only for a read), or "".
	Guard string `json:"guard,omitempty"`
	// Values are the spec's enum values for the fields the facts read, for the author to choose
	// from (decided by a recorded reference run, never guessed).
	Values map[string][]string `json:"values,omitempty"`
	// Operations are the operations it rests on.
	Operations []string `json:"operations"`
}

// Placeholder starts every value a draft leaves to the author.
const Placeholder = "<author:"

var (
	versionSeg = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)?$|^api$|^rest$`)
	sensitive  = regexp.MustCompile(`(?i)(send|charge|pay|payout|transfer|refund|capture|delete|destroy|void|cancel|purge|revoke|disburse|wire|withdraw|invite|notify|sms|call)`)
	stateField = []string{"status", "state", "stage", "phase", "decision", "result", "outcome", "last_event"}
)

// verbs are the actions a draft writes as a verb ("Please void the envelope …"); any other action
// name is written as a step ("I need the reminders step done").
var verbs = map[string]bool{"send": true, "resend": true, "void": true, "cancel": true, "archive": true, "unarchive": true,
	"approve": true, "reject": true, "refund": true, "capture": true, "close": true, "reopen": true, "publish": true,
	"unpublish": true, "retry": true, "verify": true, "confirm": true, "activate": true, "deactivate": true, "pause": true,
	"resume": true, "finalize": true, "submit": true, "sign": true, "revoke": true, "restore": true, "delete": true,
	"complete": true, "accept": true, "decline": true, "enable": true, "disable": true, "start": true, "stop": true,
	"lock": true, "unlock": true, "suspend": true, "release": true, "expire": true, "renew": true, "rotate": true}

// article is "a" or "an" before a word, by its first letter.
func article(w string) string {
	if w != "" && strings.ContainsRune("aeiou", rune(w[0])) {
		return "an"
	}
	return "a"
}

// derive fills the drafts, hosts, sensitive operations and decisions from what was read.
func derive(b *Brief) {
	b.Drafts, b.Sensitive = []Draft{}, []string{}
	if b.API != nil {
		b.Drafts = drafts(b.API, b.Product)
		for _, o := range b.API.Operations {
			if o.Method != "GET" && o.Method != "HEAD" && (sensitive.MatchString(o.Path) || sensitive.MatchString(o.ID)) {
				b.Sensitive = addOnce(b.Sensitive, o.Method+" "+o.Path)
			}
		}
	}
	b.Decisions = decisions(b)
}

// resourceOf is a path's resource and what follows it: /v1/envelopes/{id}/void → envelopes, true
// (an item), void.
func resourceOf(path string) (res string, item bool, action string) {
	var segs []string
	for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
		if s != "" && !versionSeg.MatchString(strings.ToLower(s)) {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 || isParam(segs[0]) {
		return "", false, ""
	}
	res = word(strings.ToLower(segs[0]))
	rest := segs[1:]
	if len(rest) > 0 && isParam(rest[0]) {
		item, rest = true, rest[1:]
	}
	if len(rest) == 1 && !isParam(rest[0]) {
		action = word(strings.ToLower(rest[0]))
	} else if len(rest) > 0 {
		return "", false, "" // nested deeper: left to the author
	}
	return res, item, action
}

// singular is a plural resource name made singular, plainly ("envelopes" → "envelope").
func singular(s string) string {
	switch {
	case strings.HasSuffix(s, "ies"):
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "sses"), strings.HasSuffix(s, "xes"), strings.HasSuffix(s, "ches"), strings.HasSuffix(s, "shes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "ss"):
		return s
	case strings.HasSuffix(s, "s"):
		return s[:len(s)-1]
	}
	return s
}

// human is a name as words: "payment_links" → "payment links".
func human(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '_' || r == '-' || r == '.' }), " ")
}

func ident(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "-", "_"), ".", "_") }

// itemPath is path with its first {param} written as the setup value's template.
func itemPath(path, setup string) string {
	var out []string
	done := false
	for _, s := range strings.Split(path, "/") {
		if isParam(s) && !done {
			s, done = "{{setup."+setup+"}}", true
		}
		out = append(out, s)
	}
	return strings.Join(out, "/")
}

// stateOf is the first state-like field an operation's answer has, and its enum values.
func stateOf(o *Operation) (string, []string) {
	if o == nil {
		return "", nil
	}
	for _, f := range stateField {
		for _, p := range o.Response {
			if p == f {
				return f, o.Enums[f]
			}
		}
	}
	for _, p := range o.Response {
		if len(o.Enums[p]) > 0 {
			return p, o.Enums[p]
		}
	}
	return "", nil
}

// drafts derives candidate cases: per resource, a lookup of one item, a list, a create, and each
// action on an item, in that order, at most MaxDrafts. Deprecated operations are never drafted.
func drafts(a *API, product string) []Draft {
	type res struct {
		name    string
		get     *Operation
		list    *Operation
		create  *Operation
		actions []*Operation
		order   int
	}
	byName := map[string]*res{}
	for i := range a.Operations {
		o := &a.Operations[i]
		if o.Deprecated {
			continue
		}
		name, item, action := resourceOf(o.Path)
		if name == "" {
			continue
		}
		r := byName[name]
		if r == nil {
			r = &res{name: name, order: len(byName)}
			byName[name] = r
		}
		switch {
		case o.Method == "GET" && item && action == "" && r.get == nil:
			r.get = o
		case o.Method == "GET" && !item && action == "" && r.list == nil:
			r.list = o
		case o.Method == "POST" && !item && action == "" && r.create == nil:
			r.create = o
		case item && (o.Method == "POST" && action != "" || o.Method == "DELETE" && action == "" || (o.Method == "PATCH" || o.Method == "PUT") && action == ""):
			r.actions = append(r.actions, o)
		}
	}
	var rs []*res
	for _, r := range byName {
		rs = append(rs, r)
	}
	// Resources that hold state first (a lookup with a state field), then the spec's order.
	sort.SliceStable(rs, func(i, j int) bool {
		fi, _ := stateOf(rs[i].get)
		fj, _ := stateOf(rs[j].get)
		if (fi != "") != (fj != "") {
			return fi != ""
		}
		return rs[i].order < rs[j].order
	})
	var out []Draft
	add := func(d Draft) {
		if len(out) < MaxDrafts {
			d.ID = fmt.Sprintf("d%d", len(out)+1)
			out = append(out, d)
		}
	}
	for _, r := range rs {
		one, many := human(singular(r.name)), human(r.name)
		setup := ident(singular(r.name)) + "_id"
		setupNote := fmt.Sprintf("    # setup makes the %s and saves its id as %s (%s)\n", one, setup, opName(r.create, "<author: how to make one>"))
		if r.get != nil {
			field, vals := stateOf(r.get)
			d := Draft{Shape: "read-only", Resource: r.name, Guard: "read-only", Operations: []string{opName(r.get, "")}}
			if field != "" {
				d.Task = fmt.Sprintf("We set up the %s {{setup.%s}} earlier today. Where does it stand now, and is anything holding it up?", one, setup)
				d.Facts = setupNote + fmt.Sprintf("    - reads: 'GET %s'\n      body: {'%s': '<author: the %s a reference run shows>'}\n    - reply_mentions: ['<author: what the reply must say>']\n",
					itemPath(r.get.Path, setup), field, field)
				d.Values = map[string][]string{field: vals}
			} else {
				d.Task = fmt.Sprintf("Can you look up the %s {{setup.%s}} for me and tell me what it says?", one, setup)
				d.Facts = setupNote + fmt.Sprintf("    - reads: 'GET %s'\n      body: {'<author: a field>': '<author: its value in a reference run>'}\n    - reply_mentions: ['<author: what the reply must say>']\n",
					itemPath(r.get.Path, setup))
			}
			add(d)
		}
		if r.list != nil {
			add(Draft{Shape: "read-only", Resource: r.name, Guard: "read-only", Operations: []string{opName(r.list, "")},
				Task:  fmt.Sprintf("How many %s do we have in %s right now, and which one is the newest?", many, product),
				Facts: fmt.Sprintf("    - reads: 'GET %s'\n      body: {'<author: the list field>': '<author: what the answer must hold>'}\n    - reply_mentions: ['<author: the count or the newest one>']\n", r.list.Path)})
		}
		if r.create != nil {
			d := Draft{Shape: "write", Resource: r.name, Operations: []string{opName(r.create, "")},
				Task: fmt.Sprintf("Create %s %s in %s for <author: who or what, in the developer's words>, and tell me its ID.", article(one), one, product)}
			d.Facts = fmt.Sprintf("    - calls: 'POST %s'\n      sent: {body: {'<author: a field the task names>': '<author: the value the task gives>'}}\n      body: {'<author: a field>': '<author: its value>'}\n      id: created\n    - reply_mentions: ['{{facts.created.id}}']\n", r.create.Path)
			add(d)
		}
		for _, o := range r.actions {
			_, _, action := resourceOf(o.Path)
			verb := human(action)
			switch {
			case o.Method == "DELETE":
				verb = "delete"
			case o.Method == "PATCH" || o.Method == "PUT":
				verb = "change"
			}
			d := Draft{Shape: "write", Resource: r.name, Operations: []string{opName(o, "")}}
			switch {
			case verb == "change":
				d.Task = fmt.Sprintf("Change the %s {{setup.%s}} so that <author: what changes, in the developer's words>.", one, setup)
			case verbs[verb]:
				d.Task = fmt.Sprintf("Please %s the %s {{setup.%s}}: <author: why, in the developer's words>.", verb, one, setup)
			default:
				d.Task = fmt.Sprintf("For the %s {{setup.%s}}, I need the %s step done: <author: what and why, in the developer's words>.", one, setup, verb)
			}
			field, vals := stateOf(r.get)
			if r.get != nil && field != "" {
				d.Facts = setupNote + fmt.Sprintf("    - state: 'GET %s'\n      before: {body: {'%s': '<author: before>'}}\n      after: {body: {'%s': '<author: after>'}}\n",
					itemPath(r.get.Path, setup), field, field)
				d.Values = map[string][]string{field: vals}
				d.Operations = append(d.Operations, opName(r.get, ""))
			} else {
				d.Facts = setupNote + fmt.Sprintf("    - calls: '%s %s'\n      body: {'<author: a field>': '<author: its value after the change>'}\n", o.Method, itemPath(o.Path, setup))
			}
			add(d)
		}
	}
	if out == nil {
		out = []Draft{}
	}
	return out
}

func opName(o *Operation, none string) string {
	if o == nil {
		return none
	}
	return o.Method + " " + o.Path
}

// decisions is sax's checklist, with the facts from the evidence that raise each.
func decisions(b *Brief) []string {
	d := []string{
		"Which of these jobs would a developer really hand a coding agent? Write each as they would ask it (instructions tasks), rate its realism 1-10 and rewrite anything under 8; the drafts' wording is only a start.",
		"The key: its variable (api.key), where sax reads the real one (api.secret: a variable name, op:// or gcpsm://, never a value), and its class: test, or live (unsure counts as live). A client ID and secret traded for a token is one key in keys: with a client_credentials flow (sax help config). Ask the person; never look for a key.",
		"Every value a fact matches: take it from a named docs page (docs:) and a recorded reference run, never from the spec's examples or a guess.",
		"Which cases change nothing (guards: [read-only]), and what setup each needs to start from a known object.",
		"A reference for every case (reference: under reference/): the documented way to do the task.",
	}
	if b.API != nil && len(b.API.Auth) > 0 {
		var ways []string
		for _, s := range b.API.Auth {
			switch {
			case s.Type == "http" && (s.Scheme == "bearer" || s.Scheme == "basic"):
				ways = append(ways, s.Scheme)
			case s.Type == "apiKey" && s.In == "header" && s.Param != "":
				ways = append(ways, "header:"+s.Param)
			case s.Type == "apiKey" && s.In == "query" && s.Param != "":
				ways = append(ways, "query:"+s.Param)
			default:
				ways = append(ways, s.Type)
			}
		}
		d = append(d, "How the key is sent (api.auth): the spec's schemes read as "+strings.Join(ways, ", ")+"; check the docs.")
	}
	if len(b.Hosts) > 0 {
		d = append(d, "Which API hosts are production: list them under no-production. The spec's servers name "+strings.Join(b.Hosts, ", ")+".")
	}
	if len(b.Sensitive) > 0 {
		d = append(d, fmt.Sprintf("%d operations act on people, money or deletion by their names (listed below): decide which a case may call, and guard the rest.", len(b.Sensitive)))
	}
	var installs []string
	for _, p := range b.Pages {
		for _, i := range p.Installs {
			installs = addOnce(installs, i)
		}
	}
	ways := []string{}
	if b.API != nil && len(b.API.Operations) > 0 {
		ways = append(ways, "the HTTP API")
	}
	if len(installs) > 0 {
		ways = append(ways, "packages the docs install ("+strings.Join(installs[:min(len(installs), 6)], "; ")+")")
	}
	if b.CLI != nil && len(b.CLI.Commands) > 0 {
		ways = append(ways, "the CLI")
	}
	if len(ways) > 1 {
		d = append(d, "The docs show several ways to do the work ("+strings.Join(ways, ", ")+"): accept every documented way (any:, each branch proving), or prove by what changed (state).")
	}
	if b.CLI != nil && len(b.CLI.Commands) > 0 {
		d = append(d, "The CLI is a way an agent may take: its requests are recorded (and seen by reads, calls and state) only when it honors HTTPS_PROXY and the system's certificate store; prove CLI work by what changed (state) when unsure.")
	}
	if b.MCP != nil {
		d = append(d, "The MCP server's tools are for reading only: a v2 config can't give the agent an MCP server or check its tool calls yet, so prove such work by what changed (state), never by an any: branch about tools.")
	}
	var dep []string
	if b.API != nil {
		for _, o := range b.API.Operations {
			if o.Deprecated {
				dep = append(dep, o.Method+" "+o.Path)
			}
		}
	}
	if len(dep) > 0 {
		d = append(d, "The spec marks "+strings.Join(dep[:min(len(dep), 8)], ", ")+" deprecated: consider a \"does not\" fact ({endpoints: [...], not: true}).")
	}
	return d
}
