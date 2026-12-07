package sax

import (
	"fmt"
	"regexp"
	"text/template"

	"github.com/standardax/sax/internal/runner"
)

// World.Services: the runner runs them (internal/runner/services.go); this file hands them over
// and checks them.

// serviceSpecs is World.Services for the runner.
func serviceSpecs(w World) []runner.ServiceSpec {
	out := make([]runner.ServiceSpec, 0, len(w.Services))
	for _, s := range w.Services {
		out = append(out, runner.ServiceSpec{Name: s.Name, Image: s.Image, Port: s.Port, Env: s.Env})
	}
	return out
}

// serviceAddrs are World.Services' addresses on the run's network, by name.
func serviceAddrs(w World) map[string]string { return runner.ServiceAddrs(serviceSpecs(w)) }

// withServices sets {{service "name"}} in funcs to the addresses (host:port on the run's network).
func withServices(funcs template.FuncMap, addrs map[string]string) template.FuncMap {
	funcs["service"] = func(name string) (string, error) {
		if a, ok := addrs[name]; ok {
			return a, nil
		}
		return "", fmt.Errorf("no service %q in World.Services", name)
	}
	return funcs
}

// serviceName is a service's name: its host name on the run's network, with room for a fresh
// copy's suffix (-fresh-N).
var serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// reservedSidecars are names the run's own sidecars may take.
var reservedSidecars = map[string]bool{"proxy": true, "browser": true, "mailpit": true, "person-browser": true}

// serviceFindings checks World.Services: names, images and ports.
func serviceFindings(c Case) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range c.World.Services {
		where := fmt.Sprintf("%s: World.Services %q", c.ID, s.Name)
		switch {
		case !serviceName.MatchString(s.Name):
			out = append(out, where+": want a name of lowercase letters, digits and -, starting with a letter, at most 48 characters")
		case reservedSidecars[s.Name]:
			out = append(out, where+": the name is the run's own (proxy, browser, mailpit, person-browser)")
		case seen[s.Name]:
			out = append(out, where+": two services have this name")
		}
		seen[s.Name] = true
		if s.Image == "" {
			out = append(out, where+": no Image")
		}
		if s.Port < 1 || s.Port > 65535 {
			out = append(out, where+": Port must be 1 to 65535 (where the agent reaches it)")
		}
	}
	return out
}
