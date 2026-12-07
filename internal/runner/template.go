package runner

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// templatePart is a part's place in a credential's AgentTemplate: {{.part}}, spaces allowed.
var templatePart = regexp.MustCompile(`\{\{\s*\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// TemplateParts are the parts an AgentTemplate value names, sorted, or an error when it holds
// anything else between {{ and }}.
func TemplateParts(tmpl string) ([]string, error) {
	if rest := templatePart.ReplaceAllString(tmpl, ""); strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
		return nil, fmt.Errorf("a template may hold only {{.part}}: %q", tmpl)
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range templatePart.FindAllStringSubmatch(tmpl, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("a template names no part, so it holds no secret: %q", tmpl)
	}
	sort.Strings(out)
	return out, nil
}

// RenderAgentTemplate replaces each {{.part}} in tmpl with value(part).
func RenderAgentTemplate(tmpl string, value func(part string) (string, bool)) (string, error) {
	if _, err := TemplateParts(tmpl); err != nil {
		return "", err
	}
	var missing string
	out := templatePart.ReplaceAllStringFunc(tmpl, func(m string) string {
		part := templatePart.FindStringSubmatch(m)[1]
		v, ok := value(part)
		if !ok && missing == "" {
			missing = part
		}
		return v
	})
	if missing != "" {
		return "", fmt.Errorf("the template names the part %s, which has no value", missing)
	}
	return out, nil
}

// agentParts are the parts the agent's variables carry: those with an AgentEnv variable and those
// an AgentTemplate names, sorted.
func (c CredentialSpec) agentParts() []string {
	set := map[string]bool{}
	for p := range c.AgentEnv {
		set[p] = true
	}
	for _, t := range c.AgentTemplate {
		ps, _ := TemplateParts(t)
		for _, p := range ps {
			set[p] = true
		}
	}
	return sortedKeys(set)
}
