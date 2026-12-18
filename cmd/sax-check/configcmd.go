package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/saxconfig"
)

// configNames are the config files sax-check finds by itself in the current folder.
var configNames = []string{"sax.yaml", "sax.yml", "sax.json", "vendor.json"}

// findConfig is the one config file in dir, or an error naming them all when there are several:
// a config is never picked when it's ambiguous.
func findConfig(dir string) (string, error) {
	var found []string
	for _, n := range configNames {
		if fi, err := os.Stat(filepath.Join(dir, n)); err == nil && fi.Mode().IsRegular() {
			found = append(found, n)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no config here: write sax.yaml (or name one with -config)")
	case 1:
		return filepath.Join(dir, found[0]), nil
	}
	return "", fmt.Errorf("several configs here (%s): name one with -config", strings.Join(found, ", "))
}

const configUsage = `usage: sax-check config check|expand|flatten|schema [flags]

  check    every problem with the config, its includes and its tests (exit 1 on an error);
           --fix makes the mechanical fixes first (--dry-run: shows them)
  expand   the v1 config-suite document a v2 config expands into
  flatten  one v2 file with the includes resolved, and its source map
  schema   the JSON Schema of v2 configs (-v1: of v1 config suites)`

// runConfigCmd is sax-check config: the v2 format's commands.
func runConfigCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprintln(stdout, configUsage)
		return 0
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, configUsage)
		return 2
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("sax-check config "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	config := fs.String("config", "", "the config (default: the one config file in this folder: sax.yaml, sax.yml, sax.json or vendor.json)")
	format := fs.String("format", "text", "text or json")
	var out *string
	var withMap, fix, dryRun *bool
	switch sub {
	case "check":
		fix = fs.Bool("fix", false, "make the mechanical fixes (quoting a value, renaming a misspelled key), never one that touches a key's class, a secret, guards, allow, expect_errors or a proof fact")
		dryRun = fs.Bool("dry-run", false, "with --fix, print the fixes as a diff and write nothing")
	case "expand":
		withMap = fs.Bool("map", false, "print the source map (JSON Pointer to file:line:col) instead of the document")
	case "flatten":
		out = fs.String("o", "sax.flat.yaml", "the flattened config's file name, in the config's folder; its line map goes beside it (.map.json)")
	case "schema":
		isV1 := fs.Bool("v1", false, "the schema of v1 config suites")
		if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
			return code
		}
		if fs.NArg() > 0 {
			fmt.Fprintln(stderr, configUsage)
			return 2
		}
		if *isV1 {
			stdout.Write(saxconfig.Schema())
		} else {
			stdout.Write(configv2.Schema())
		}
		return 0
	default:
		fmt.Fprintln(stderr, configUsage)
		return 2
	}
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, configUsage)
		return 2
	}
	path := *config
	if path == "" {
		wd, _ := os.Getwd()
		p, err := findConfig(wd)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		path = p
	}
	switch sub {
	case "check":
		if *dryRun && !*fix {
			fmt.Fprintln(stderr, "--dry-run goes with --fix")
			return 2
		}
		if *fix {
			if code := configFix(path, *dryRun, stdout, stderr); code != 0 || *dryRun {
				return code
			}
		}
		return configCheck(path, *format, stdout, stderr)
	case "expand":
		exp, ds, code := expandOrSay(path, *format, stdout, stderr)
		if exp == nil {
			return code
		}
		printDiagnostics(ds, *format, stderr)
		if *withMap {
			m := map[string]string{}
			for _, p := range exp.Pointers() {
				m[p] = exp.SourceMap[p].String()
			}
			assets := exp.Assets
			if assets == nil {
				assets = []configv2.Asset{}
			}
			printJSON(stdout, map[string]any{"digest": exp.Digest, "defaults_rev": configv2.DefaultsRev, "sax_rev": exp.SaxRev,
				"assets": assets, "map": m, "origins": exp.Origins})
			return 0
		}
		stdout.Write(exp.Document)
		return 0
	default: // flatten
		return configFlatten(path, *out, *format, stdout, stderr)
	}
}

// expandOrSay loads a v2 config, saying why when it isn't one or doesn't expand.
func expandOrSay(path, format string, stdout, stderr io.Writer) (*configv2.Expansion, configv2.Diagnostics, int) {
	b, err := configv2.ReadFile(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, nil, 2
	}
	if v, _, err := configv2.DetectVersion(path, b); err != nil {
		fmt.Fprintln(stderr, err)
		return nil, nil, 1
	} else if v < 2 {
		fmt.Fprintf(stderr, "%s is a v1 config: it is its own expansion\n", path)
		return nil, nil, 2
	}
	exp, ds := configv2.Load(path)
	if exp == nil {
		printDiagnostics(ds, format, stdout)
		return nil, ds, 1
	}
	return exp, ds, 0
}

// configCheck is config check: the v2 config's own findings, then what the v1 loader and the
// config's tests find in its expansion. A v1 config gets the second part only.
func configCheck(path, format string, stdout, stderr io.Writer) int {
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ds := checkDiagnostics(path)
	printDiagnostics(ds, format, stdout)
	if ds.HasErrors() {
		return 1
	}
	return 0
}

// loadCodeRE is a v1 problem's own finding code at the start of its message.
var loadCodeRE = regexp.MustCompile(`^(V-[A-Z][A-Z0-9-]+) (.*)$`)

// checkDiagnostics are every finding config check reports for the config at path.
func checkDiagnostics(path string) configv2.Diagnostics {
	b, err := configv2.ReadFile(path)
	if err != nil {
		return configv2.Diagnostics{{File: filepath.Base(path), Code: "V-LOAD", Level: configv2.Error, Message: err.Error()}}
	}
	v, _, err := configv2.DetectVersion(path, b)
	if err != nil {
		return configv2.Diagnostics{{File: filepath.Base(path), Code: "V-VERSION", Level: configv2.Error, Message: err.Error()}}
	}
	var ds configv2.Diagnostics
	if v == 2 {
		exp, found := configv2.Load(path)
		ds = found
		if exp == nil {
			return ds
		}
	}
	c, err := saxconfig.Open(path, nil)
	if err != nil {
		var ps saxconfig.Problems
		if errors.As(err, &ps) {
			for _, p := range ps {
				code, msg := "V-LOAD", p.Message
				if m := loadCodeRE.FindStringSubmatch(msg); m != nil {
					code, msg = m[1], m[2] // a v1 check's own code ("V-H2H-BARE pick.head_to_head[0]: ...")
				}
				ds = append(ds, configv2.Diagnostic{File: p.Path, Code: code, Level: configv2.Error, Message: msg})
			}
		} else {
			ds = append(ds, configv2.Diagnostic{File: filepath.Base(path), Code: "V-LOAD", Level: configv2.Error, Message: err.Error()})
		}
		return ds
	}
	for _, w := range c.Warnings {
		if v == 2 && strings.HasPrefix(w.Message, "W-") {
			continue // the v2 finding, listed above
		}
		ds = append(ds, configv2.Diagnostic{File: w.Path, Code: "W-LOAD", Level: configv2.Warning, Message: w.Message})
	}
	for _, f := range c.Findings {
		ds = append(ds, configv2.Diagnostic{File: f.Path, Code: "V-FOLDER", Level: configv2.Error, Message: f.Message})
	}
	if vc, err := LoadConfig(path); err == nil && vc.Pick != nil && vc.guardsLeft != nil {
		ds = append(ds, configv2.Diagnostic{File: filepath.Base(path), Code: "W-PREFERENCE-GUARDS", Level: configv2.Warning,
			Message: "preference run refuses this config: its guards are in the config-suite form, which sax-check's pick step doesn't apply",
			Fix:     "keep the pick study in a config of its own, without those guards (its runs carry no key)"})
	}
	for _, r := range append(c.RunTests(), c.RunGuardTests()...) {
		if len(r.Failures) > 0 {
			ds = append(ds, configv2.Diagnostic{File: r.Path, Code: "V-TEST", Level: configv2.Error,
				Message: fmt.Sprintf("the test %q fails: %s", r.Name, strings.Join(r.Failures, "; "))})
		}
	}
	return ds
}

// printDiagnostics writes findings one a line, or as JSON; "no findings" when there are none.
func printDiagnostics(ds configv2.Diagnostics, format string, w io.Writer) {
	if format == "json" {
		if ds == nil {
			ds = configv2.Diagnostics{}
		}
		printJSON(w, map[string]any{"diagnostics": ds, "errors": ds.HasErrors()})
		return
	}
	if len(ds) == 0 {
		fmt.Fprintln(w, "no findings")
		return
	}
	for _, d := range ds {
		fmt.Fprintln(w, d.String())
	}
}

func printJSON(w io.Writer, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	w.Write(b.Bytes())
}

// configFlatten writes the v2 config with its includes merged, as one YAML file beside it, and a
// map from each of its lines to where the line's value was written. It writes only when the
// file expands exactly as the config does, and never over a config, an include or a link.
func configFlatten(path, out, format string, stdout, stderr io.Writer) int {
	src, ds := configv2.Read(path)
	if src == nil {
		printDiagnostics(ds, format, stdout)
		return 1
	}
	exp, ds := configv2.Expand(src)
	if exp == nil {
		printDiagnostics(ds, format, stdout)
		return 1
	}
	if strings.ContainsAny(out, `/\`) || out == "" || out == "." || out == ".." || !strings.HasSuffix(out, ".yaml") {
		fmt.Fprintln(stderr, "-o: a .yaml file name in the config's folder (sax.flat.yaml)")
		return 2
	}
	for _, f := range src.Files {
		if strings.EqualFold(f.Name, out) {
			fmt.Fprintf(stderr, "-o: %s is the config's own file\n", out)
			return 2
		}
	}
	for _, n := range configNames {
		if strings.EqualFold(n, out) {
			fmt.Fprintf(stderr, "-o: %s is a config's name: flattened, it would be found in its place\n", out)
			return 2
		}
	}
	doc, lines := configv2.Flatten(src)
	// The flattened file must read and expand as the config does.
	tmp, err := os.MkdirTemp("", "sax-flatten-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, out), doc, 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	flat, fds := configv2.Load(filepath.Join(tmp, out))
	if flat == nil || !bytes.Equal(flat.Document, exp.Document) {
		fmt.Fprintln(stderr, "the flattened file doesn't expand as the config does; nothing was written")
		for _, d := range fds {
			fmt.Fprintln(stderr, d.String())
		}
		return 1
	}
	var m bytes.Buffer
	enc := json.NewEncoder(&m)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"file": out, "digest": exp.Digest, "lines": lines})
	mapName := strings.TrimSuffix(out, ".yaml") + ".map.json"
	// The map first: it's generated, so a failure after it loses nothing of the author's.
	if err := writeInside(src.Dir, mapName, m.Bytes()); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := writeInside(src.Dir, out, doc); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s and %s\n", filepath.Join(src.Dir, out), filepath.Join(src.Dir, mapName))
	return 0
}

// writeInside writes a file in dir, refusing a name that is a link, through a root at dir.
func writeInside(dir, name string, b []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a plain file: not writing over it", name)
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
