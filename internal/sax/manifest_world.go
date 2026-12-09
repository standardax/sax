// How a case's World, credentials, guards and limits read in the manifest.

package sax

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/manifest"
)

func worldText(w World, given []string, where map[string]string) manifest.World {
	var m manifest.World
	m.Sandbox = "strict: the agent runs in a container whose only way out is sax's proxy, which records every request"
	if w.Repo != "" {
		m.Repo = w.Repo + " (copied fresh for each run)"
	}
	if g := w.RepoGit; g != nil {
		m.RepoGit = g.URL + " at " + g.Ref
		if g.Folder != "" {
			m.RepoGit += ", working in " + g.Folder
		}
	}
	for _, sk := range w.Skills {
		from := sk.Dir
		if sk.Page != "" {
			from = sk.Page
		}
		m.Skills = append(m.Skills, sk.Name+" from "+from)
	}
	m.Env = slices.Sorted(maps.Keys(w.Env))
	m.SetupFiles = w.SetupFiles
	for _, p := range w.Prepare {
		m.Prepare = append(m.Prepare, strings.Join(p, " "))
	}
	for _, sv := range w.Services {
		m.Services = append(m.Services, fmt.Sprintf("%s: %s on port %d", sv.Name, sv.Image, sv.Port))
	}
	for _, c := range worldCredentials(w) { // a credential only an MCP server names too
		m.Credentials = append(m.Credentials, credentialText(c, inList(given, c.Name)))
	}
	for _, g := range w.Guards {
		m.Guards = append(m.Guards, guardText(g))
	}
	for _, s := range w.MCP {
		at := s.URL
		if at == "" {
			at = "local: " + strings.Join(s.Cmd, " ")
		}
		line := s.Name + " (" + at + ")"
		if s.Credential != nil {
			line += ", authenticated with " + s.Credential.Name
		}
		m.MCP = append(m.MCP, line)
	}
	m.Inboxes = w.Inboxes
	if w.Person != nil {
		if w.Person.Approve {
			m.Person = "a simulated person approves consent pages as " + w.Person.Account.Name
		} else {
			m.Person = "a simulated person refuses consent pages"
		}
	}
	m.Browser = w.Browser
	if w.Reset != nil {
		m.Reset = "code at " + orUnknown(where["Reset"]) + ", run on the host before each run"
	}
	if w.Cleanup != nil {
		m.Cleanup = "code at " + orUnknown(where["Cleanup"]) + ", run on the host after each run"
	}
	return m
}

// notGiven ends a credential's text when Drive gives it neither at Start nor by Handover.
const notGiven = "; not given to the agent by Drive on empty replies"

func credentialText(c Credential, given bool) string {
	var b strings.Builder
	b.WriteString(c.Name + ": ")
	realSecret := false
	switch f := c.Flow.(type) {
	case nil, StaticKey:
		b.WriteString("a static key")
	case ClientCredentials:
		b.WriteString("OAuth client credentials, exchanged at " + f.TokenURL.text())
		realSecret = f.PassTokens
	case AuthCode:
		b.WriteString("OAuth authorization code, signed in as " + f.Account.Name)
		realSecret = f.PassTokens
	case DeviceCode:
		b.WriteString("OAuth device code, approved as " + f.Account.Name)
	case MCPOAuth:
		b.WriteString("an MCP server's OAuth token from mcp-auth, refreshed by the proxy")
	case Signing:
		b.WriteString("a signing secret")
		realSecret = true
	default:
		fmt.Fprintf(&b, "flow %T", f)
	}
	var parts []string
	for _, p := range slices.Sorted(maps.Keys(c.Secrets)) {
		s := p + " (read from " + c.Secrets[p]
		if v, ok := c.AgentEnv[p]; ok {
			s += "; the agent sees " + v
		}
		if pl := c.Placement[p]; len(pl) > 0 {
			s += "; swapped only in " + strings.Join(pl, ", ")
		}
		parts = append(parts, s+")")
	}
	if len(parts) > 0 {
		b.WriteString("; parts " + strings.Join(parts, ", "))
	}
	if len(c.AgentTemplate) > 0 {
		b.WriteString("; the agent also sees " + strings.Join(slices.Sorted(maps.Keys(c.AgentTemplate)), ", ") + ", built from templates with the parts as placeholders")
	}
	if len(c.Scope) > 0 {
		b.WriteString("; used on " + patternsText(c.Scope))
	}
	switch {
	case func() bool { _, ok := c.Flow.(Signing); return ok }():
		b.WriteString(". The agent gets the REAL secret (Signing); records redact it")
	case realSecret:
		b.WriteString(". The agent gets placeholders for the parts and REAL tokens (PassTokens); records redact them")
	default:
		b.WriteString(". The agent gets placeholders, never the real secret; the proxy swaps them on the way out")
	}
	if c.Live {
		b.WriteString("; LIVE: real money or real data, run only with -allow-live")
	}
	if given {
		b.WriteString("; given at the first turn")
	} else {
		b.WriteString(notGiven)
	}
	return b.String()
}

func guardText(g Guard) string {
	var s string
	if g.server != "" {
		s = fmt.Sprintf("%s: blocks MCP calls to %s's tools %s", g.name, g.server, strings.Join(g.tools, ", "))
	} else if g.gqlKind != "" {
		s = fmt.Sprintf("%s: blocks GraphQL %ss to %s", g.name, g.gqlKind, patternsText(g.to))
		if len(g.gqlFields) > 0 {
			s += " with root fields " + strings.Join(g.gqlFields, ", ")
		}
	} else if g.mcpMethods != nil {
		s = fmt.Sprintf("%s: blocks MCP %s to %s", g.name, strings.Join(g.mcpMethods, ", "), patternsText(g.to))
	} else {
		method := g.method
		if method == "" || method == "*" {
			method = "any method"
		}
		s = fmt.Sprintf("%s: blocks %s to %s", g.name, method, patternsText(g.to))
	}
	var conds []string
	for _, k := range slices.Sorted(maps.Keys(g.body)) {
		conds = append(conds, "body "+k+" is "+describeM(g.body[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.params)) {
		conds = append(conds, "parameter "+k+" is "+describeM(g.params[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.headers)) {
		conds = append(conds, "header "+k+" is "+describeM(g.headers[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.args)) {
		conds = append(conds, "argument "+k+" is "+describeM(g.args[k]))
	}
	if len(conds) > 0 {
		s += " when " + strings.Join(conds, " and ")
	}
	return s
}

func limitsText(l Limits) string {
	var parts []string
	if l.Turns > 0 {
		t := "turns"
		if l.Turns == 1 {
			t = "turn"
		}
		parts = append(parts, fmt.Sprintf("%d %s", l.Turns, t))
	}
	if l.USD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of agent spend", l.USD))
	}
	if l.Timeout > 0 {
		parts = append(parts, l.Timeout.String())
	}
	if l.VendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend", l.VendorUSD))
	}
	if l.GradeVendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend for grading, apart from the agent's", l.GradeVendorUSD))
	}
	if l.CaseVendorUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f of vendor spend across the case's runs in a run folder", l.CaseVendorUSD))
	}
	var charges []string
	for _, c := range l.Charges {
		method := c.Method
		if method == "" || method == "*" {
			method = "request"
		}
		ch := fmt.Sprintf("$%g per %s to %s", c.USD, method, c.To.text())
		if c.PerItem != "" {
			ch += " per element of " + c.PerItem + " in the body"
		}
		unit := c.Unit
		if unit == "" {
			unit = "number"
		}
		if c.PerBody != "" {
			ch += " times the " + unit + " at " + c.PerBody + " in the body"
		}
		if c.PerResponse != "" {
			ch += " times the " + unit + " at " + c.PerResponse + " in the response (stops later calls only)"
		}
		charges = append(charges, ch)
	}
	out := "none"
	if len(parts) > 0 {
		out = "at most " + strings.Join(parts, ", ")
	}
	if len(charges) > 0 {
		out += "; vendor spend counted as " + strings.Join(charges, "; ")
	}
	return out
}

func credSpecsOf(cs []Credential, dry dryResult) []manifest.Cred {
	var out []manifest.Cred
	for _, c := range cs {
		s := manifest.Cred{Name: c.Name, AgentGets: "placeholders", Live: c.Live, Placement: c.Placement}
		switch f := c.Flow.(type) {
		case nil, StaticKey:
			s.Flow = "static key"
		case ClientCredentials:
			s.Flow = "OAuth client credentials"
			if f.PassTokens {
				s.AgentGets = "real tokens"
			}
		case AuthCode:
			s.Flow = "OAuth authorization code, signed in as " + f.Account.Name
			if f.PassTokens {
				s.AgentGets = "real tokens"
			}
		case DeviceCode:
			s.Flow = "OAuth device code, approved as " + f.Account.Name
		case MCPOAuth:
			s.Flow = "MCP OAuth token (mcp-auth)"
		case Signing:
			s.Flow, s.AgentGets = "signing secret", "the real secret"
		default:
			s.Flow = fmt.Sprintf("flow %T", f)
		}
		for _, p := range c.Scope {
			s.Scope = append(s.Scope, p.text())
		}
		switch {
		case inList(dry.given, c.Name):
			s.Given = "start"
		case dry.handedOver[c.Name] > 0:
			s.Given = fmt.Sprintf("turn %d", dry.handedOver[c.Name])
		}
		out = append(out, s)
	}
	return out
}

func guardSpecOf(g Guard) manifest.GuardSpec {
	s := manifest.GuardSpec{Name: g.name, Server: g.server, Tools: g.tools}
	if g.method != "*" {
		s.Method = g.method
	}
	if g.gqlKind != "" {
		s.Method = "GraphQL " + g.gqlKind
		if len(g.gqlFields) > 0 {
			s.Method += " " + strings.Join(g.gqlFields, ", ")
		}
	}
	if g.mcpMethods != nil {
		s.Method = "MCP " + strings.Join(g.mcpMethods, ", ")
	}
	for _, p := range g.to {
		s.To = append(s.To, patternBase(p))
		for _, e := range p.except {
			s.Except = append(s.Except, e.text())
		}
	}
	for _, k := range slices.Sorted(maps.Keys(g.body)) {
		s.When = append(s.When, "body "+k+" is "+describeM(g.body[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.params)) {
		s.When = append(s.When, "parameter "+k+" is "+describeM(g.params[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.headers)) {
		s.When = append(s.When, "header "+k+" is "+describeM(g.headers[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(g.args)) {
		s.When = append(s.When, "argument "+k+" is "+describeM(g.args[k]))
	}
	return s
}

// patternBase is a pattern's text without its exceptions.
func patternBase(p Pattern) string {
	p.except = nil
	return p.text()
}

func limitSpecOf(l Limits) *manifest.LimitSpec {
	s := &manifest.LimitSpec{Turns: l.Turns, USD: l.USD, TimeoutSec: l.Timeout.Seconds(), VendorUSD: l.VendorUSD, CaseVendorUSD: l.CaseVendorUSD,
		GradeVendorUSD: l.GradeVendorUSD}
	if _, charges, ok := strings.Cut(limitsText(Limits{Charges: l.Charges}), "vendor spend counted as "); ok {
		s.Charges = strings.Split(charges, "; ")
	}
	return s
}
