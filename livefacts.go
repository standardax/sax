package sax

import (
	"slices"
	"strings"
)

// liveFacts are saxhook.LiveFacts: the suite's Live credentials, the MCP servers they
// authenticate and the guards every case using one has, each a line in the manifest's words.
func (s *Suite) liveFacts() []string {
	var creds, servers []string
	guards := map[string]int{} // a guard's text: how many live cases have it
	live := 0
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	for _, c := range s.cases {
		if c.Skip != "" || len(liveCredentials(c)) == 0 {
			continue
		}
		live++
		for _, cr := range worldCredentials(c.World) {
			if cr.Live {
				add(&creds, "credential "+liveCredentialText(cr))
			}
		}
		for _, m := range c.World.MCP {
			if m.Credential == nil || !m.Credential.Live {
				continue
			}
			at := m.URL
			if at == "" {
				at = "local: " + strings.Join(m.Cmd, " ")
			}
			add(&servers, "MCP server "+m.Name+" ("+at+"), authenticated with "+m.Credential.Name)
		}
		var seen []string
		for _, g := range c.World.Guards {
			if t := guardText(g); !slices.Contains(seen, t) {
				seen = append(seen, t)
				guards[t]++
			}
		}
	}
	if live == 0 {
		return nil
	}
	var gs []string
	for t, n := range guards {
		if n == live { // a guard only some live cases have doesn't hold for the others
			gs = append(gs, "guard "+t)
		}
	}
	if len(gs) == 0 {
		gs = []string{"guards: none"}
	}
	slices.Sort(creds)
	slices.Sort(servers)
	slices.Sort(gs)
	return slices.Concat(creds, servers, gs)
}

// liveCredentialText is a Live credential as the manifest describes it, without what the notice
// says itself (that it's live) or what depends on Drive (when the agent is given it).
func liveCredentialText(c Credential) string {
	t := credentialText(c, true)
	t = strings.TrimSuffix(t, "; given at the first turn")
	return strings.TrimSuffix(t, "; LIVE: real money or real data, run only with -allow-live")
}
