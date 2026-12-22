package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/standardax/sax/internal/runner"
)

// fix's live side: the released version of each -package, installed in the live runs (the
// recording run and every baseline run) as the candidate's is in its runs, so the pair differs
// only in the version. sax asks the public registry once, from this machine, before anything
// runs, and pins the exact version: a release published mid-fix doesn't change the live side.

// The registries asked (tests point them at a local server).
var (
	npmRegistryURL  = "https://registry.npmjs.org"
	pypiRegistryURL = "https://pypi.org"
)

// releaseTimeout bounds one registry lookup; releaseBodyMax a registry answer's bytes (PyPI's
// JSON lists every release ever made: tens of MiB for a big SDK, read only up to its info).
const (
	releaseTimeout = 30 * time.Second
	releaseBodyMax = 64 << 20
)

// releaseClient asks the registries: no cookies or credentials, at most 5 redirects, each to the
// same host over the same scheme (PyPI redirects an unnormalized name to its canonical one).
var releaseClient = &http.Client{
	Timeout: releaseTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
			return errors.New("a redirect to another host")
		}
		return nil
	},
}

// released is what the registry says of a package: its latest release, and for npm its dist-tags
// (a tag the candidate names resolves through them).
type released struct {
	version string
	tags    map[string]string
}

// lookupReleased asks p's registry for its latest release: npm's dist-tags (latest), PyPI's
// info.version (its latest release, never a prerelease unless every release is one).
func lookupReleased(ctx context.Context, p runner.Package) (released, error) {
	var u string
	switch p.Manager {
	case "npm":
		u = npmRegistryURL + "/-/package/" + url.PathEscape(p.Name) + "/dist-tags"
	case "pip":
		u = pypiRegistryURL + "/pypi/" + url.PathEscape(p.Name) + "/json"
	default:
		return released{}, fmt.Errorf("the manager is npm or pip, not %q", p.Manager)
	}
	ctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return released{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := releaseClient.Do(req)
	if err != nil {
		return released{}, errors.New("the registry couldn't be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return released{}, fmt.Errorf("the registry answered %d", resp.StatusCode)
	}
	body := io.LimitReader(resp.Body, releaseBodyMax)
	var r released
	if p.Manager == "npm" {
		if err := json.NewDecoder(body).Decode(&r.tags); err != nil {
			return released{}, errors.New("the registry's answer isn't the dist-tags JSON")
		}
		r.version = r.tags["latest"]
	} else if r.version, err = pypiInfoVersion(body); err != nil {
		return released{}, err
	}
	if !pkgVersion.MatchString(r.version) {
		return released{}, errors.New("the registry's answer names no released version")
	}
	return r, nil
}

// pypiInfoVersion reads info.version from PyPI's package JSON, decoding only up to "info" (its
// first key) and skipping everything else whole.
func pypiInfoVersion(body io.Reader) (string, error) {
	bad := errors.New("the registry's answer isn't PyPI's package JSON")
	dec := json.NewDecoder(body)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", bad
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return "", bad
		}
		if k, _ := t.(string); k == "info" {
			var info struct {
				Version string `json:"version"`
			}
			if err := dec.Decode(&info); err != nil {
				return "", bad
			}
			return info.Version, nil
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", bad
		}
	}
	return "", bad
}

// livePackages are the live side's packages for fix's -package list: each at the version
// -live-package names, else at the registry's latest release. A candidate that would install the
// same version on both sides is refused (nothing would differ), as is a lookup that fails. Every
// refusal is before anything runs.
func livePackages(ctx context.Context, pkgs []runner.Package, pinned []runner.Package) ([]runner.Package, error) {
	byName := map[string]string{}
	for _, l := range pinned {
		byName[l.Manager+":"+l.Name] = l.Version
	}
	var out []runner.Package
	for _, p := range pkgs {
		v, pinnedOK := byName[p.Manager+":"+p.Name]
		var tags map[string]string
		// An npm tag your change names (latest, next) is read through the dist-tags even when the
		// live version is pinned, so a tag pointing at it is caught.
		if !pinnedOK || p.Manager == "npm" && p.File == "" && npmTag(p.Version) {
			r, err := lookupReleased(ctx, p)
			if err != nil {
				return nil, fmt.Errorf("-package %s: its released version, for the live runs, couldn't be read: %v (-live-package %s:%s@<version> names it; -no-live-package runs the live side without it)",
					p, err, p.Manager, p.Name)
			}
			tags = r.tags
			if !pinnedOK {
				v = r.version
			}
		}
		if p.File == "" && (p.Version == v || tags[p.Version] == v) {
			return nil, fmt.Errorf("-package %s: the live runs install %s too, so nothing would differ", p, v)
		}
		out = append(out, runner.Package{Manager: p.Manager, Name: p.Name, Version: v, Live: true})
	}
	return out, nil
}

// fixLivePackages reads -live-package: npm:<name>@<version> or pip:<name>@<version> (a version,
// never a file), each naming a -package's manager and name once.
func fixLivePackages(specs []string, pkgs []runner.Package) ([]runner.Package, error) {
	out, err := fixPackages(specs)
	if err != nil {
		return nil, errors.New(strings.Replace(err.Error(), "-package", "-live-package", 1))
	}
	seen := map[string]bool{}
	for i, l := range out {
		key := l.Manager + ":" + l.Name
		switch {
		case l.File != "":
			return nil, fmt.Errorf("-live-package %s: the live side's version is one the registry has, not a file", specs[i])
		case seen[key]:
			return nil, fmt.Errorf("-live-package names %s twice", key)
		case !hasPackage(pkgs, l.Manager, l.Name):
			return nil, fmt.Errorf("-live-package %s: no -package names %s", specs[i], key)
		}
		seen[key] = true
	}
	return out, nil
}

// npmTag reports whether an npm version names a dist-tag (latest, next), not a version: a tag
// doesn't start with a digit or a "v" and a digit.
func npmTag(v string) bool {
	v = strings.TrimPrefix(v, "v")
	return v == "" || v[0] < '0' || v[0] > '9'
}

func hasPackage(pkgs []runner.Package, mgr, name string) bool {
	for _, p := range pkgs {
		if p.Manager == mgr && p.Name == name {
			return true
		}
	}
	return false
}
