package sax

import (
	"strings"
	"testing"
)

// validate refuses a World.Registries entry the pre-flight can't check, before any run.
func TestRegistriesValidated(t *testing.T) {
	for regs, want := range map[string]string{
		"maven":                 "unknown registry",
		"none,npm":              "stands alone",
		"https://x.example/ $x": "holds a space",
	} {
		c := Case{ID: "x/regs", World: World{Registries: strings.Split(regs, ",")}}
		if f := strings.Join(worldFindings(c), "; "); !strings.Contains(f, "World.Registries") || !strings.Contains(f, want) {
			t.Errorf("%s: %q", regs, f)
		}
	}
	for _, regs := range [][]string{nil, {"none"}, {"npm", "pypi", "https://npm.internal.example/"}} {
		if f := worldFindings(Case{ID: "x/regs", World: World{Registries: regs}}); len(f) > 0 {
			t.Errorf("%q refused: %v", regs, f)
		}
	}
}

// validate refuses a World.Ports entry the proxy can't take, before any run.
func TestWorldPortsChecked(t *testing.T) {
	for _, ports := range [][]int{{53}, {443}, {3128}, {0}, {8443, 8443}} {
		if f := strings.Join(worldFindings(Case{ID: "x/ports", World: World{Ports: ports}}), "; "); !strings.Contains(f, "World.Ports") {
			t.Errorf("%v: %q", ports, f)
		}
	}
	if f := worldFindings(Case{ID: "x/ports", World: World{Ports: []int{8443}}}); len(f) > 0 {
		t.Errorf("8443 refused: %v", f)
	}
}
