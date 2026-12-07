// Rendering a world's templates: its environment and the functions its templates may call.

package sax

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"text/template"

	"github.com/standardax/sax/internal/runner"
)

// templateFuncs are the functions of wordings and World.Env values: {{env "name"}} (a
// credential's agent variable names), {{runid}}, {{inbox "name"}} (an inbox's address, from
// inboxes) and {{browser}} (World.Browser's websocket, "" for none). {{service "name"}} fails here: withServices gives it the world's services.
func templateFuncs(runID string, creds []Credential, inboxes func(name string) (string, bool), browser string) template.FuncMap {
	return template.FuncMap{
		"env": func(name string) (string, error) {
			for _, c := range creds {
				if c.Name != name {
					continue
				}
				var names []string
				for _, v := range c.AgentEnv {
					names = append(names, v)
				}
				for k := range c.AgentTemplate {
					names = append(names, k)
				}
				sort.Strings(names)
				return strings.Join(names, ", "), nil
			}
			return "", fmt.Errorf("no credential %q", name)
		},
		"runid": func() string { return runID },
		"inbox": func(name string) (string, error) {
			if inboxes != nil {
				if v, ok := inboxes(name); ok {
					return v, nil
				}
			}
			return "", fmt.Errorf("no inbox %q in World.Inboxes", name)
		},
		"service": func(name string) (string, error) {
			return "", fmt.Errorf("no service %q: World.Services' addresses aren't known here", name)
		},
		"browser": func() (string, error) {
			if browser == "" {
				return "", errors.New("the case has no World.Browser")
			}
			return browser, nil
		},
	}
}

// browserWS is World.Browser's websocket URL, or "".
func browserWS(w World) string {
	if !w.Browser {
		return ""
	}
	return runner.BrowserWS
}

// templateLiteral is text as a template that renders to itself: a "{{" in it is no action.
func templateLiteral(text string) string { return strings.ReplaceAll(text, "{{", `{{"{{"}}`) }

// renderTemplate renders text (a wording, or a World.Env value) with funcs and vars; missing
// keys are errors.
func renderTemplate(name, text string, funcs template.FuncMap, vars map[string]any) (string, error) {
	t, err := template.New(name).Funcs(funcs).Option("missingkey=error").Parse(text)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, vars); err != nil {
		return "", err
	}
	return b.String(), nil
}

// renderEnv renders World.Env's values like a wording (with no Vars): {{runid}}, {{env "name"}},
// {{service "name"}}. The sandbox, Prepare, Grade and offline Exec all get the rendered values.
func renderEnv(w World, runID string, inboxes map[string]string) (map[string]string, error) {
	return renderEnvWith(w, runID, inboxes, nil)
}

// renderEnvWith is renderEnv with the services' addresses as the runner gives them (nil for the
// world's own).
func renderEnvWith(w World, runID string, inboxes, services map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(w.Env))
	if services == nil {
		services = serviceAddrs(w)
	}
	funcs := withServices(templateFuncs(runID, w.Credentials, func(name string) (string, bool) { v, ok := inboxes[name]; return v, ok }, browserWS(w)), services)
	for _, k := range slices.Sorted(maps.Keys(w.Env)) {
		v, err := renderTemplate("World.Env "+k, w.Env[k], funcs, nil)
		if err != nil {
			return nil, fmt.Errorf("World.Env %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}
