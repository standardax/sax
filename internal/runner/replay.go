package runner

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Replay is one arm of sax fix: the web cassette, and the candidate's page overlays, shims,
// package versions, skills and files. The proxy alone gets the cassette, pages and shims, through
// the sandbox's proxy mounts: the agent never sees the cassette or the candidate's pages. A package
// is installed in the agent's container after Prepare, before the start snapshot; a skill beside
// World.Skills; files (candfiles.go) in the agent's container alone, before Prepare.
type Replay struct {
	Cassette string // a host directory (absolute) the proxy reads and writes; "" for none
	Strict   bool   // a cassette miss is a 504, not a live fetch
	Pages    []Page
	PageURLs []PageURL
	Shims    []proxy.Shim
	Packages []Package
	Skills   []Skill // Dir absolute
	Files    []File
	// Hosts are what the cassette may serve (proxy.Replay.Hosts): the vendor's hosts and the
	// candidate's; everything else is live.
	Hosts []string
}

// NeedsMounts says whether the proxy needs the sandbox's proxy mounts for r: a cassette or pages
// (false for nil).
func (r *Replay) NeedsMounts() bool {
	return r != nil && (r.Cassette != "" || len(r.Pages) > 0)
}

// Package is a package version a run installs: Manager "npm" or "pip", Name, and either Version
// (a version or tag the registry has) or File (an absolute host path to a tarball, or for pip a
// wheel or sdist). Live marks the released version fix installs in the live runs (the recording
// run and the baseline's), so they differ from the candidate's only in the version; else it's the
// candidate's.
type Package struct {
	Manager, Name, Version, File string
	Live                         bool
}

// side is whose package p is, as the run's notes and errors say it.
func (p Package) side() string {
	if p.Live {
		return "live side's"
	}
	return "candidate's"
}

// String is the package as -package names it: npm:<name>@<version or file>.
func (p Package) String() string {
	v := p.Version
	if p.File != "" {
		v = filepath.Base(p.File)
	}
	return p.Manager + ":" + p.Name + "@" + v
}

// PackagesDir is where a candidate's package files are copied in the agent's container (root's,
// readable), each in its own numbered folder.
const PackagesDir = "/opt/packages"

// installArgvs are the commands installing p, from its copy at file in the container when it has
// one: npm install (saved to package.json, as a release of it would be), or pip install in the
// Python first on the agent's PATH. A pip archive is installed even when the same version is
// already (Prepare installed the release a patched wheel replaces): first forced, without its
// dependencies, so nothing else is reinstalled or upgraded; then again, for any dependency it
// adds.
func (p Package) installArgvs(file string) ([][]string, error) {
	if strings.HasPrefix(p.Name, "-") || strings.HasPrefix(p.Version, "-") || strings.HasPrefix(file, "-") {
		return nil, fmt.Errorf("package %s: a name, version or file starting with \"-\" would be read as a flag", p)
	}
	switch p.Manager {
	case "npm":
		target := p.Name + "@" + p.Version
		if file != "" {
			target = file
		}
		return [][]string{{"npm", "install", "--no-audit", "--no-fund", target}}, nil
	case "pip":
		pip := []string{"python3", "-m", "pip", "install", "--disable-pip-version-check", "--no-input"}
		if file == "" {
			return [][]string{append(pip, p.Name+"=="+p.Version)}, nil
		}
		forced := append(append([]string(nil), pip...), "--force-reinstall", "--no-deps", file)
		return [][]string{forced, append(append([]string(nil), pip...), file)}, nil
	}
	return nil, fmt.Errorf("package %s: the manager is npm or pip", p)
}

// packageTimeout bounds one candidate package's install.
const packageTimeout = 10 * time.Minute

// installPackages installs the run's packages (the candidate's, or in fix's live runs the released
// versions) in the agent's working folder, in order, after Prepare: a file is copied in first. A
// package that fails to install fails the run.
func (r *run) installPackages(sb sandbox.Instance) error {
	if r.spec.Replay == nil {
		return nil
	}
	for i, p := range r.spec.Replay.Packages {
		file := ""
		if p.File != "" {
			file = path.Join(PackagesDir, strconv.Itoa(i), filepath.Base(p.File))
			if err := sb.CopyIn(r.ctx, p.File, file); err != nil {
				return fmt.Errorf("the %s package %s: %w", p.side(), p, err)
			}
		}
		argvs, err := p.installArgvs(file)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(r.ctx, packageTimeout)
		for _, argv := range argvs {
			res, err := sb.Exec(ctx, argv, sandbox.ExecOptions{Dir: AgentDir(r.spec.RepoGit)})
			if err != nil || res.ExitCode != 0 {
				cancel()
				out := string(r.redact(append(res.Stderr, res.Stdout...)))
				if len(out) > 2048 {
					out = out[len(out)-2048:]
				}
				return fmt.Errorf("installing the %s package %s: exit %d %v: %s", p.side(), p, res.ExitCode, err, strings.TrimSpace(out))
			}
		}
		cancel()
		what := "candidate package: "
		if p.Live {
			what = "live package (the released version): "
		}
		r.notes = append(r.notes, what+p.String()+" installed before the first turn")
	}
	return nil
}

// Page serves the files in Dir (an absolute host directory) in place of the live pages under
// Prefix.
type Page struct {
	Prefix, Dir string
}

// PageURL serves the agent's reads under Origin (an http(s) URL prefix) from the same path under
// Preview, a public preview's URL, fetched live through the proxy (its dial filter applies); the
// record keeps the origin's URL.
type PageURL struct {
	Origin, Preview string
}

// Where the proxy finds them.
var (
	cassetteMount = sandbox.ProxyMountDir + "/cassette"
	pagesMount    = sandbox.ProxyMountDir + "/pages"
)

// proxyReplay is the proxy's replay config for the run's arm (nil outside fix).
func (r *run) proxyReplay() *proxy.Replay {
	rp := r.spec.Replay
	if rp == nil {
		return nil
	}
	out := &proxy.Replay{Strict: rp.Strict, Registries: proxy.DefaultRegistries, Shims: rp.Shims, Hosts: rp.Hosts}
	if rp.Cassette != "" {
		out.Cassette = cassetteMount
	}
	for i, pg := range rp.Pages {
		out.Pages = append(out.Pages, proxy.PageOverlay{Prefix: pg.Prefix, Dir: path.Join(pagesMount, strconv.Itoa(i))})
	}
	for _, pu := range rp.PageURLs {
		out.PageURLs = append(out.PageURLs, proxy.URLOverlay{Prefix: pu.Origin, Target: pu.Preview})
	}
	return out
}

// replayMounts are the proxy's mounts for the run's arm: the cassette read-write, each
// candidate directory read-only.
func (r *run) replayMounts() []sandbox.Mount {
	rp := r.spec.Replay
	if rp == nil {
		return nil
	}
	var ms []sandbox.Mount
	if rp.Cassette != "" {
		ms = append(ms, sandbox.Mount{Host: rp.Cassette, Container: cassetteMount})
	}
	for i, pg := range rp.Pages {
		ms = append(ms, sandbox.Mount{Host: pg.Dir, Container: path.Join(pagesMount, strconv.Itoa(i)), ReadOnly: true})
	}
	return ms
}

// replayNotes say how the proxy served the run's reads: counts by kind, and every miss's URL.
func replayNotes(reqs []rec.Request, strict bool) []string {
	counts := map[string]int{}
	var misses, shimErrs []string
	seen := map[string]bool{}
	for _, q := range reqs {
		if q.ShimError != "" {
			shimErrs = append(shimErrs, "shim "+q.ShimError+" ("+q.Method+" "+q.URL+")")
		}
		if q.Replay == "" {
			continue
		}
		counts[q.Replay]++
		if q.Replay == proxy.ReplayMiss && !seen[q.Method+" "+q.URL] {
			seen[q.Method+" "+q.URL] = true
			misses = append(misses, q.Method+" "+q.URL)
		}
	}
	var parts []string
	for _, k := range []string{proxy.ReplayHit, proxy.ReplayMiss, proxy.ReplayOverlay, proxy.ReplayShimmed} {
		if counts[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
		}
	}
	if len(parts) == 0 {
		return append([]string{"replay: the agent read nothing the cassette serves"}, shimErrs...)
	}
	notes := append([]string{"replay: " + strings.Join(parts, ", ")}, shimErrs...)
	how := "fetched live and added to the cassette"
	if strict {
		how = "answered 504 (-strict-replay)"
	}
	for _, m := range misses {
		notes = append(notes, "replay miss: "+m+" ("+how+")")
	}
	return notes
}
