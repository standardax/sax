package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

// The candidate inputs run and fix share: a candidate's pages (-pages), a public preview served
// in place of an origin (-pages-url), shims (-shim), package versions (-package), skills
// (-skill) and files (-files), each checked against the case. fix measures them against the live surface; run makes
// one cheap trial with them, recorded as such (rec.Record.Candidates), so report marks the run
// and accept refuses it.

// CandidateArgs are the candidate flags as given.
type CandidateArgs struct {
	Pages, PagesURL, Shims, Packages, Skills, Files StringList
	// Resolve looks up a -pages-url preview's addresses (nil: the system's resolver).
	Resolve func(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Flags registers the candidate Flags; where says where the candidate applies ("in the
// candidate arm", "in this run").
func (a *CandidateArgs) Flags(fs *flag.FlagSet, where string) {
	fs.Var(&a.Pages, "pages", "a candidate's pages, <url-prefix>=<dir>: files served in place of the live pages under the prefix, "+where+" (repeatable)")
	fs.Var(&a.PagesURL, "pages-url", "a candidate's public preview, <origin>=<preview-url>: the agent's reads under the origin fetched from the preview instead, "+where+", recorded under the origin's URL (repeatable). A preview on this machine or a private network (localhost, 127.0.0.0/8, ::1, *.localhost, host.docker.internal, RFC 1918, link-local, also after resolving the name) is refused before any run, exit 2: runs can't reach it, so build the docs to static files and pass the folder with -pages <origin>=./out, or deploy a public preview")
	fs.Var(&a.Shims, "shim", "a candidate's shim file (a JSON array of rules over an API's answers), "+where+" (repeatable)")
	fs.Var(&a.Packages, "package", "a candidate's package version, npm:<name>@<version or tarball> or pip:<name>@<version or wheel/sdist>, installed after Prepare "+where+" (repeatable)")
	fs.Var(&a.Skills, "skill", "a candidate's agent skill, a folder holding SKILL.md, named by the folder, added to the skills "+where+" (Claude Code, OpenCode, Pi, Cursor; repeatable)")
	fs.Var(&a.Files, "files", "a candidate's files, <host-path>=<dest>: a folder's contents (or a file) placed at dest in the agent's environment before Prepare, "+where+", part of the starting workspace (repeatable). dest is under /work, /home/agent or /usr/local/overrides/bin (root's, first on the agent's PATH: for a CLI wrapper). Refused: .., any other place, symlinks, FIFOs and devices, .git folders and files, files over 32 MiB, and a file holding a value shaped like a key or one of the run's real values")
}

func (a CandidateArgs) empty() bool {
	return len(a.Pages)+len(a.PagesURL)+len(a.Shims)+len(a.Packages)+len(a.Skills)+len(a.Files) == 0
}

// candidates are the candidate inputs checked: the runner's settings, fix's manifest inputs
// (raw shims), and the record's list.
type candidates struct {
	pages  []runner.Page
	urls   []runner.PageURL
	shims  []proxy.Shim
	raw    []json.RawMessage
	pkgs   []runner.Package
	skills []runner.Skill
	files  []runner.File
	record []rec.Candidate
}

// ResolveCandidates checks the candidate flags against c and every harness the run uses; formats
// are the product's registered secret formats, which -files must not hold a match of.
func (a CandidateArgs) ResolveCandidates(ctx context.Context, c *suite.CaseInfo, harnesses []string, formats detect.Config) (candidates, error) {
	var out candidates
	var err error
	if out.pages, err = fixPages(a.Pages); err != nil {
		return out, err
	}
	if out.urls, err = PagesURLs(ctx, a.PagesURL, a.Resolve); err != nil {
		return out, err
	}
	if out.shims, out.raw, err = FixShims(a.Shims, c); err != nil {
		return out, err
	}
	if out.pkgs, err = fixPackages(a.Packages); err != nil {
		return out, err
	}
	if out.files, err = CandidateFiles(a.Files, formats); err != nil {
		return out, err
	}
	for _, h := range harnesses {
		if out.skills, err = FixSkills(a.Skills, c, h); err != nil {
			return out, err
		}
	}
	out.record, err = out.recordList(a.Shims)
	return out, err
}

// replay is the runner's settings for a run with the candidates and no cassette (nil for none).
func (c candidates) replay() *runner.Replay {
	if len(c.record) == 0 {
		return nil
	}
	return &runner.Replay{Pages: c.pages, PageURLs: c.urls, Shims: c.shims, Packages: c.pkgs, Skills: c.skills, Files: c.files}
}

// recordList is the record's list: each input with its content's hash.
func (c candidates) recordList(shimFiles []string) ([]rec.Candidate, error) {
	var out []rec.Candidate
	for _, p := range c.pages {
		h, err := treeHash(p.Dir)
		if err != nil {
			return nil, fmt.Errorf("-pages %s: %w", p.Dir, err)
		}
		out = append(out, rec.Candidate{Flag: "-pages", Value: p.Prefix + "=" + p.Dir, SHA256: h})
	}
	for _, u := range c.urls {
		out = append(out, rec.Candidate{Flag: "-pages-url", Value: u.Origin + "=" + u.Preview})
	}
	for _, f := range shimFiles {
		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, fmt.Errorf("-shim %s: %w", f, err)
		}
		h, err := fileHash(abs)
		if err != nil {
			return nil, fmt.Errorf("-shim %s: %w", f, err)
		}
		out = append(out, rec.Candidate{Flag: "-shim", Value: abs, SHA256: h})
	}
	for _, p := range c.pkgs {
		cand := rec.Candidate{Flag: "-package", Value: p.Manager + ":" + p.Name + "@" + p.Version}
		if p.File != "" {
			cand.Value = p.Manager + ":" + p.Name + "@" + p.File
			h, err := fileHash(p.File)
			if err != nil {
				return nil, fmt.Errorf("-package %s: %w", p.File, err)
			}
			cand.SHA256 = h
		}
		out = append(out, cand)
	}
	for _, s := range c.skills {
		h, err := treeHash(s.Dir)
		if err != nil {
			return nil, fmt.Errorf("-skill %s: %w", s.Dir, err)
		}
		out = append(out, rec.Candidate{Flag: "-skill", Value: s.Dir, SHA256: h})
	}
	for _, f := range c.files {
		h, err := pathHash(f.Host)
		if err != nil {
			return nil, fmt.Errorf("-files %s: %w", f.Host, err)
		}
		out = append(out, rec.Candidate{Flag: "-files", Value: f.Host + "=" + f.Dest, SHA256: h})
	}
	return out, nil
}

// CandidateFiles reads -files: <host-path>=<dest>, checked as a run places them
// (runner.CheckFiles, with the product's registered secret formats), but for the run's real values, which the
// run checks.
func CandidateFiles(specs []string, formats detect.Config) ([]runner.File, error) {
	var out []runner.File
	for _, sp := range specs {
		i := strings.LastIndex(sp, "=")
		if i <= 0 || i == len(sp)-1 {
			return nil, fmt.Errorf("-files wants <host-path>=<dest>, not %q", sp)
		}
		abs, err := filepath.Abs(sp[:i])
		if err != nil {
			return nil, err
		}
		out = append(out, runner.File{Host: abs, Dest: sp[i+1:]})
	}
	if err := runner.CheckFiles(out, formats); err != nil {
		return nil, err
	}
	return out, nil
}

// pathHash is a folder's treeHash, or a file's hash.
func pathHash(p string) (string, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return treeHash(p)
	}
	return fileHash(p)
}

func fileHash(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// treeHash is the SHA-256 of a folder's regular files: each one's slash-separated path and
// SHA-256, a line each, in path order.
func treeHash(dir string) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		h, err := fileHash(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		lines = append(lines, filepath.ToSlash(rel)+" "+h)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

// PagesURLs reads -pages-url: <origin>=<preview-url>, both http(s) URLs with no query. The
// preview must be public: a loopback, private or link-local address, or a name that is one or
// resolves to one, is refused before any run starts, with what to do instead.
func PagesURLs(ctx context.Context, specs []string, resolve func(context.Context, string) ([]net.IPAddr, error)) ([]runner.PageURL, error) {
	if resolve == nil {
		resolve = net.DefaultResolver.LookupIPAddr
	}
	var out []runner.PageURL
	for _, sp := range specs {
		i := strings.Index(sp, "=")
		if i <= 0 {
			return nil, fmt.Errorf("-pages-url wants <origin>=<preview-url>, not %q", sp)
		}
		origin, preview := sp[:i], sp[i+1:]
		for _, x := range []string{origin, preview} {
			u, err := url.Parse(x)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
				return nil, fmt.Errorf("-pages-url %q: %q must be an http(s) URL with no query", sp, x)
			}
		}
		pu, _ := url.Parse(preview)
		if err := publicPreview(ctx, pu, origin, resolve); err != nil {
			return nil, err
		}
		out = append(out, runner.PageURL{Origin: origin, Preview: preview})
	}
	return out, nil
}

// publicPreview refuses a preview whose host is loopback, private, link-local or unspecified, a
// local name (localhost, *.localhost, host.docker.internal, .local, .internal, a single label),
// or a name resolving to such an address, saying what to do instead.
func publicPreview(ctx context.Context, u *url.URL, origin string, resolve func(context.Context, string) ([]net.IPAddr, error)) error {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	refuse := func(where string) error {
		return fmt.Errorf("-pages-url: %s is %s, and runs can't reach it (the sandbox's proxy only reaches public addresses). Build the docs to static files and pass the folder instead: -pages %s=./out. Or deploy a public preview and pass its URL",
			u.Scheme+"://"+u.Host, where, strings.TrimSuffix(origin, "/"))
	}
	const here, private = "on this machine", "on a private network"
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil { // zones included: Public refuses them
		if ip.Unmap().IsLoopback() || ip.IsUnspecified() {
			return refuse(here)
		}
		if !netguard.Public(ip) {
			return refuse(private)
		}
		return nil
	}
	if host == "localhost" || host == "host.docker.internal" || strings.HasSuffix(host, ".localhost") {
		return refuse(here)
	}
	if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return refuse(private)
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addrs, err := resolve(rctx, host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("-pages-url: the preview's host %s doesn't resolve (%v): pass a public preview's URL", host, err)
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a.IP)
		if ok && (ip.Unmap().IsLoopback() || ip.IsUnspecified()) {
			return refuse(here)
		}
		if !ok || !netguard.Public(ip.WithZone(a.Zone)) {
			return refuse(private)
		}
	}
	return nil
}

// WithCandidates checks run's candidate flags against its case (one, with -case) and the
// harnesses it uses, and sets the run's candidate settings: the candidate alone, no cassette.
func WithCandidates(ctx context.Context, s *suite.Suite, o RunOptions, a CandidateArgs, harnesses []string) (RunOptions, error) {
	if a.empty() {
		return o, nil
	}
	if o.Case == "" {
		return o, errors.New("candidates (-pages, -pages-url, -shim, -package, -skill, -files) are tried on one case: give -case")
	}
	c := s.Case(o.Case)
	if c == nil {
		return o, fmt.Errorf("no case %q", o.Case)
	}
	if len(harnesses) == 0 {
		harnesses = []string{o.WithHarnessDefaults().Harness}
	}
	cands, err := a.ResolveCandidates(ctx, c, harnesses, s.Formats)
	if err != nil {
		return o, err
	}
	o.Replay, o.Candidates = cands.replay(), cands.record
	return o, nil
}
