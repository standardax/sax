// Package optin names the integrations a suite links by choice. Each is a public package under
// integrations/ whose init registers an internal implementation (a secret source, a run store, a
// locker, a judge provider, an inbox); a registry that knows a name only an unlinked integration
// provides refuses it with the import line that links it.
package optin

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Module is the module the integration packages are in.
const Module = "github.com/standardax/sax"

// Import is the import path of the integration package pkg ("gcp": integrations/gcp).
func Import(pkg string) string { return Module + "/integrations/" + pkg }

// ErrUnlinked is wrapped by every *Error.
var ErrUnlinked = errors.New("an integration this build doesn't link")

// Error is a name (What: "gcpsm://", "the judge provider jev") that integration package Package
// provides, used in a build that doesn't link it.
type Error struct{ What, Package string }

// Error says what links it: gcpsm:// needs the gcp integration: add import _
// "github.com/standardax/sax/integrations/gcp" to your suite's main.
func (e *Error) Error() string {
	return fmt.Sprintf("%s needs the %s integration: add import _ %q to your suite's main", e.What, e.Package, Import(e.Package))
}

// Unwrap is ErrUnlinked.
func (e *Error) Unwrap() error { return ErrUnlinked }

// Usage is how a flag's value is given, for its help: the linked choices ("local (the default)",
// "gs://bucket/prefix (…)") joined as "a, b or c", then each name of unlinked (scheme or provider
// → integration) that isn't linked, with the integration it needs and suffix after the name
// ("://" for a scheme): "local (the default); gs:// with integrations/gcp".
func Usage(linked []string, unlinked map[string]string, isLinked func(name string) bool, suffix string) string {
	out := joinOr(linked)
	var names []string
	for n := range unlinked {
		if !isLinked(n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for i, n := range names {
		if i == 0 {
			out += "; "
		} else {
			out += ", "
		}
		out += n + suffix + " with integrations/" + unlinked[n]
	}
	return out
}

func joinOr(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " or " + xs[len(xs)-1]
}
