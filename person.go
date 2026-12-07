package sax

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/secrets"
)

// World.Person and the AuthCode and DeviceCode flows, as sax hands them to internal/runner
// (internal/runner/person.go).
//
// The person drives consent, sign-in and device pages generically, but no real provider's pages
// have been checked yet: until real providers' pages are tested, a person, an
// AuthCode or DeviceCode flow, and an MCP server with an AuthCode credential are supported only
// against sax's fake OAuth server, a World.Services entry with Image runner.FakeOAuthImage (or it pinned by digest)
// ("known providers"). Anything else is refused before a run, and by validate.

// fakeOAuth reports whether s is sax's fake OAuth server.
func fakeOAuth(s Service) bool { return runner.IsFakeOAuthImage(s.Image) }

// knownHosts are the hosts the person may sign in on: the world's fake OAuth servers, name:port.
func knownHosts(w World) map[string]bool {
	out := map[string]bool{}
	for _, s := range w.Services {
		if fakeOAuth(s) && s.Port > 0 {
			out[strings.ToLower(s.Name)+":"+strconv.Itoa(s.Port)] = true
		}
	}
	return out
}

// personUnsupported is what unsupported refuses of the person and its flows.
func personUnsupported(w World) []string {
	var out []string
	known := knownHosts(w)
	const why = "until test accounts for real providers exist, the simulated person signs in only on sax's fake OAuth server (World.Services, Image " + runner.FakeOAuthImage + ")"
	if w.Person != nil && len(known) == 0 {
		out = append(out, "a simulated person against an unknown provider: "+why)
	}
	for _, cr := range worldCredSpecs(w) {
		if cr.Flow != runner.FlowAuthCode && cr.Flow != runner.FlowDeviceCode {
			continue
		}
		name := map[string]string{runner.FlowAuthCode: "AuthCode", runner.FlowDeviceCode: "DeviceCode"}[cr.Flow]
		if w.Person == nil {
			out = append(out, fmt.Sprintf("the %s flow without World.Person, who completes it (credential %s)", name, cr.Name))
		}
		var unknown []string
		for _, s := range cr.Scope {
			if !known[strings.ToLower(s.Host)] {
				unknown = append(unknown, s.Host)
			}
		}
		if len(cr.Scope) == 0 || len(unknown) > 0 {
			out = append(out, fmt.Sprintf("the %s flow against an unknown provider (credential %s: %s): %s", name, cr.Name, strings.Join(unknown, ", "), why))
		}
	}
	return out
}

var accountNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// personFindings are validate's findings about the person's accounts (serviceFindings checks the
// services).
func personFindings(c Case) []string {
	var out []string
	w := c.World
	check := func(where string, a Account) {
		if !accountNameRE.MatchString(a.Name) {
			out = append(out, fmt.Sprintf("%s: %s: the account needs a name of letters, digits, - and _", c.ID, where))
		}
		if a.Secrets["password"] == "" || (a.Secrets["email"] == "" && a.Secrets["username"] == "") {
			out = append(out, fmt.Sprintf("%s: %s: account %s needs a password and an email or username (parts of Secrets)", c.ID, where, a.Name))
		}
		for _, part := range slices.Sorted(maps.Keys(a.Secrets)) {
			switch part {
			case "email", "username", "password", "totp_seed":
			default:
				out = append(out, fmt.Sprintf("%s: %s: account %s has a part %q the person never uses: email, username, password, totp_seed", c.ID, where, a.Name, part))
			}
			if err := secrets.Check(a.Secrets[part]); err != nil && !errors.Is(err, secrets.ErrRefused) {
				out = append(out, fmt.Sprintf("%s: %s: account %s, part %s: %v", c.ID, where, a.Name, part, err))
			}
		}
	}
	if w.Person != nil {
		check("World.Person", w.Person.Account)
	}
	for _, cr := range worldCredentials(w) {
		switch f := cr.Flow.(type) {
		case AuthCode:
			if f.Account.Name != "" || len(f.Account.Secrets) > 0 {
				check("credential "+cr.Name, f.Account)
			}
		case DeviceCode:
			if f.Account.Name != "" || len(f.Account.Secrets) > 0 {
				check("credential "+cr.Name, f.Account)
			}
		}
	}
	return out
}

// accountSpec is an account for the runner (nil for an empty one: the person's own is used).
func accountSpec(a Account) *runner.AccountSpec {
	if a.Name == "" && len(a.Secrets) == 0 {
		return nil
	}
	return &runner.AccountSpec{Name: a.Name, Secrets: a.Secrets}
}

// personSpec is World.Person for the runner.
func personSpec(w World) *runner.PersonSpec {
	p := w.Person
	if p == nil {
		return nil
	}
	ps := &runner.PersonSpec{Account: runner.AccountSpec{Name: p.Account.Name, Secrets: p.Account.Secrets}, Approve: p.Approve}
	for _, l := range p.ApproveLinks {
		ps.ApproveLinks = append(ps.ApproveLinks, l.spec())
	}
	return ps
}

// personSource is the source of the person's requests, which Requests() leaves out: they aren't
// the agent's.
const personSource = runner.PersonSource
