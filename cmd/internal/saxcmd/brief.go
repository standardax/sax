package saxcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/internal/brief"
	"github.com/standardax/sax/internal/probe"
)

// briefValueFlags are discover brief's flags that take a value (the rest are booleans).
var briefValueFlags = []string{"o", "out-dir", "config", "openapi", "mcp", "docs", "probe-timeout", "cli", "cli-bin"}

type briefOpts struct {
	out, cfg, openapi, mcp, cliSpec, cliBin, outDir string
	docs                                            multiFlag
	local, force, print                             bool
	timeout                                         time.Duration
}

func briefFlagSet(o *briefOpts) *flag.FlagSet {
	fs := flag.NewFlagSet("sax test <domain>", flag.ContinueOnError)
	fs.StringVar(&o.out, "o", "brief.md", "where brief.md goes; brief.json goes beside it")
	fs.StringVar(&o.cfg, "config", "", "a vendor.json or sax.yaml to take the product's home, docs, domains (and, from a vendor.json, openapi and mcp) from")
	fs.StringVar(&o.openapi, "openapi", "", "the OpenAPI spec: a URL, or a local file")
	fs.StringVar(&o.mcp, "mcp", "", "the hosted MCP server's URL")
	fs.Var(&o.docs, "docs", "a docs root or page to read (again for more)")
	fs.BoolVar(&o.local, "local", false, "read a dev server on this machine: the target and every URL must be loopback (http allowed)")
	fs.BoolVar(&o.force, "force", false, "replace a brief.md or brief.json already there")
	fs.DurationVar(&o.timeout, "probe-timeout", 3*time.Minute, "the whole read's deadline")
	fs.StringVar(&o.cliSpec, "cli", "", "a vendor CLI to read the --help tree of, in containers with no network: npm:<package>[@version] or image:<ref>")
	fs.StringVar(&o.cliBin, "cli-bin", "", "the CLI's command name (with -cli)")
	fs.BoolVar(&o.print, "print", false, "print brief.md's text on stdout and write no file (sax test <domain>)")
	fs.StringVar(&o.outDir, "out-dir", "", "write brief.md and brief.json in this folder, made if needed (sax test <domain> --out)")
	return fs
}

// runBriefCmd is sax-check discover brief <domain|url>: it reads the product (the static probe,
// the OpenAPI spec, the MCP server's tools, llms.txt and the docs pages) and writes brief.md and
// brief.json. It spends nothing.
func runBriefCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var o briefOpts
	fs := briefFlagSet(&o)
	fs.SetOutput(stderr)
	out, cfg, openapi, mcp := &o.out, &o.cfg, &o.openapi, &o.mcp
	local, force, timeout, cliSpec, cliBin, print, outDir := &o.local, &o.force, &o.timeout, &o.cliSpec, &o.cliBin, &o.print, &o.outDir
	flags, positional, err := splitPositional(args, briefValueFlags)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if code, ok := parseFlags(fs, flags, stdout, stderr); !ok {
		return code
	}
	docs := o.docs
	if len(positional) > 1 {
		fmt.Fprintln(stderr, "usage: sax test <domain|url> [--out dir] [-config file] [-openapi url|file] [-mcp url] [-docs url]... [-local] [-force]")
		return 2
	}
	t := brief.Target{Docs: docs}
	if *cfg != "" {
		c, err := LoadConfig(*cfg)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		t.URL, t.Domains, t.Product, t.OpenAPI, t.MCP = c.Home, c.Domains, c.Product, c.OpenAPI, c.MCP
		t.Docs = append(append([]string{}, c.Docs...), docs...)
		if t.URL == "" && len(c.Domains) > 0 {
			t.URL = "https://" + c.Domains[0] + "/"
		}
	}
	if len(positional) == 1 {
		t.URL = positional[0]
	}
	if t.URL == "" {
		fmt.Fprintln(stderr, "sax test needs the product: a domain or URL (example.com), or -config")
		return 2
	}
	if t.URL, err = targetURL(t.URL, *local); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	localPort := ""
	if *local {
		// A dev server: the config's public home, domains, spec and server aren't this one's.
		u, _ := url.Parse(t.URL)
		t.Domains, localPort = []string{u.Hostname()}, u.Port()
		if localPort == "" {
			localPort = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		if *cfg != "" {
			t.OpenAPI, t.MCP, t.Docs = "", "", docs
		}
	}
	if *openapi != "" {
		if strings.Contains(*openapi, "://") {
			t.OpenAPI = *openapi
		} else {
			t.OpenAPI, t.OpenAPIFile = "", *openapi
		}
	}
	if *mcp != "" {
		t.MCP = *mcp
	}
	if *local {
		for _, u := range append([]string{t.OpenAPI, t.MCP}, t.Docs...) {
			if u != "" && !loopbackURL(u) {
				fmt.Fprintf(stderr, "-local reads this machine only: %s isn't a loopback URL\n", u)
				return 2
			}
		}
	}
	if (*cliSpec == "") != (*cliBin == "") {
		fmt.Fprintln(stderr, "-cli and -cli-bin go together: the package or image, and the command it installs")
		return 2
	}
	if *cliSpec != "" {
		if err := brief.CheckCLISpec(*cliSpec, *cliBin); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if *outDir != "" {
		if *print || *out != "brief.md" {
			fmt.Fprintln(stderr, "-out-dir names the folder brief.md and brief.json go in: not with -print or -o")
			return 2
		}
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		*out = filepath.Join(*outDir, "brief.md")
	}
	mdPath := *out
	jsonPath := strings.TrimSuffix(mdPath, filepath.Ext(mdPath)) + ".json"
	if filepath.Ext(mdPath) == ".json" {
		fmt.Fprintln(stderr, "-o names brief.md; brief.json goes beside it: give a .md name")
		return 2
	}
	paths, probePath := []string{mdPath, jsonPath}, "" // probe.json too, beside them in -out-dir only
	if *outDir != "" {
		probePath = filepath.Join(*outDir, "probe.json")
		paths = append(paths, probePath)
	}
	for _, p := range paths {
		if *print {
			break
		}
		if err := writable(p, *force); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	opts := probeOptions
	if !*local {
		opts = sandboxProbeOptions(probeOptions, os.Getenv, os.ReadFile)
	}
	c := brief.NewClient(opts, localPort)
	rctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	fmt.Fprintf(stderr, "sax-check: reading %s for an authoring brief (no model, no key)…\n", t.URL)
	b, prep := brief.Run(rctx, c, t)
	if *cliSpec != "" {
		cli, err := readCLI(ctx, *cliSpec, *cliBin, stderr)
		if err != nil { // the brief is still written, saying why the CLI wasn't read
			fmt.Fprintln(stderr, err)
			cli = &brief.CLI{Spec: *cliSpec, Bin: *cliBin, Commands: []brief.Command{}, Skipped: []string{}, Notes: []string{err.Error()}}
		}
		b.SetCLI(cli)
	}
	if *print {
		fmt.Fprint(stdout, b.Markdown())
		return briefFound(b, "brief: printed", stderr, stderr)
	}
	if err := writeBrief(b, prep, mdPath, jsonPath, probePath, *force); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return briefFound(b, "brief: "+mdPath+" and "+jsonPath, stdout, stderr)
}

// writeBrief writes brief.md, brief.json and, when probePath is set, the probe's whole report
// (probe.json, in its schema). Every file is written beside its place first, so a failed write
// changes nothing; only when putting one in place fails are the ones it put there that weren't
// there before removed (never half a brief: a run without -force would refuse the next try).
func writeBrief(b *brief.Brief, prep *probe.Report, mdPath, jsonPath, probePath string, force bool) error {
	paths, data := []string{mdPath, jsonPath}, [][]byte{[]byte(b.Markdown()), b.JSON()}
	if probePath != "" {
		raw, err := json.MarshalIndent(prep, "", "  ")
		if err != nil {
			return err
		}
		paths, data = append(paths, probePath), append(data, append(raw, '\n'))
	}
	var staged []string
	for i, p := range paths {
		tmp, err := stageFile(p, data[i])
		if err != nil {
			for _, t := range staged {
				os.Remove(t)
			}
			return err
		}
		staged = append(staged, tmp)
	}
	existed := map[string]bool{}
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			existed[p] = true
		}
	}
	for i, p := range paths {
		if err := placeFile(staged[i], p, force); err != nil {
			for _, t := range staged[i+1:] {
				os.Remove(t)
			}
			for _, w := range paths[:i] {
				if !existed[w] {
					os.Remove(w)
				}
			}
			return err
		}
	}
	return nil
}

// briefFound says what the brief read after what (where it went), on w, and exits 1 when nothing
// could be read (said on stderr).
func briefFound(b *brief.Brief, what string, w, stderr io.Writer) int {
	fmt.Fprintf(w, "%s: %d operations, %d MCP tools, %d pages, llms.txt %s, %d drafts\n", what,
		b.Found.Operations, b.Found.Tools, b.Found.Pages, map[bool]string{true: "found", false: "none"}[b.Found.LLMS], len(b.Drafts))
	if b.Found.Operations == 0 && b.Found.Tools == 0 && b.Found.Pages == 0 && !b.Found.LLMS && b.Found.CLI == 0 {
		fmt.Fprintln(stderr, "brief: nothing could be read from the product (the brief's notes and probe results say why)")
		return 1
	}
	return 0
}

// splitPositional splits args into flags (with their values) and positional arguments, so a
// target may stand before, between or after the flags.
func splitPositional(args, valued []string) (flags, positional []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return flags, append(positional, args[i+1:]...), nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		for _, v := range valued {
			if name == v {
				if i+1 >= len(args) {
					return nil, nil, fmt.Errorf("-%s needs a value", name)
				}
				i++
				flags = append(flags, args[i])
			}
		}
	}
	return flags, positional, nil
}

// targetURL is a domain or URL as the home page to read: https:// for a bare domain; with local,
// a loopback URL only (http allowed), and without it https only.
func targetURL(s string, local bool) (string, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("%q isn't a domain or an http(s) URL", s)
	}
	if local && !loopbackURL(s) {
		return "", fmt.Errorf("-local reads this machine only: %s isn't a loopback address (127.0.0.1, ::1, localhost)", u.Host)
	}
	if !local && u.Scheme != "https" {
		return "", fmt.Errorf("%s: the brief reads public sites over https (a dev server on this machine: -local)", s)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

// loopbackURL reports whether u's host is a loopback address or localhost.
func loopbackURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// writable refuses a path that isn't a regular file or a new one, and a file already there unless
// force.
func writable(p string, force bool) error {
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s isn't a regular file: the brief isn't written over it", p)
	case !force:
		return fmt.Errorf("%s is already there: -force replaces it", p)
	}
	return nil
}

// writeFileSafe writes p through a new file beside it: renamed into place with force (a symlink at
// p replaced, never followed), else linked, which fails if anything is at p by then.
func writeFileSafe(p string, b []byte, force bool) error {
	tmp, err := stageFile(p, b)
	if err != nil {
		return err
	}
	return placeFile(tmp, p, force)
}

// stageFile writes b to a new file beside p (mode 0644) and returns its name: placeFile puts it
// in place.
func stageFile(p string, b []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// placeFile moves a staged file to p: renamed over it with force, else linked so a file that
// appeared meanwhile is never replaced. The staged file is gone either way.
func placeFile(tmp, p string, force bool) error {
	if !force {
		err := os.Link(tmp, p)
		os.Remove(tmp)
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s appeared while the brief was read: -force replaces it", p)
		}
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// readCLI reads a vendor CLI's --help tree in the sandbox, never on the host (tests replace it).
var readCLI = func(ctx context.Context, spec, bin string, stderr io.Writer) (*brief.CLI, error) {
	fmt.Fprintf(stderr, "sax-check: reading %s's help in the sandbox (%s)…\n", bin, spec)
	d, err := brief.NewDockerCLI(ctx, spec, bin)
	if err != nil {
		return nil, err
	}
	cli := brief.WalkCLI(ctx, d, spec, bin) // its own bounds: 5 minutes, 80 commands, 10 seconds each
	if err := d.Close(); err != nil {
		fmt.Fprintln(stderr, "warning:", err)
	}
	return cli, nil
}
