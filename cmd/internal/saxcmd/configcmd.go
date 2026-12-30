package saxcmd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/suite"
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

const configUsage = `usage: sax config check|expand|flatten|pack|schema|manifest|plan|samples|record|pin|crawl|inventory|live-notice [flags]

  check    every problem with the config, its includes and its tests (exit 1 on an error);
           --fix makes the mechanical fixes first (--dry-run: shows them)
  expand   the v1 config-suite document a v2 config expands into
  flatten  one v2 file with the includes resolved, and its source map
  pack     each starter repo and reference as an archive (-all: setup and grading folders too), and
           assets.json: what a hosted save's envelope lists
  schema   the JSON Schema of v2 configs (-v1: of v1 config suites)

  manifest | plan | samples | record   what a person approves, each case's steps, imported samples, recorded
                                       references (record spends: it asks first)
  pin                                  lock images, models and the judge in sax.lock
  crawl | inventory                    crawl the product's pages once; read the saved inventory
  live-notice                          the live-key notice for a command's credentials and cap`

type configCmdOpts struct {
	config, format, out               string
	withMap, fix, dryRun, packAll, v1 bool
}

// configFlagSet builds the flag set for a sax-check config subcommand.
func configFlagSet(sub string, o *configCmdOpts) (*flag.FlagSet, bool) {
	fs := flag.NewFlagSet("sax-check config "+sub, flag.ContinueOnError)
	fs.StringVar(&o.config, "config", "", "the config (default: the one config file in this folder: sax.yaml, sax.yml, sax.json or vendor.json)")
	fs.StringVar(&o.format, "format", "text", "text or json")
	switch sub {
	case "check":
		fs.BoolVar(&o.fix, "fix", false, "make the mechanical fixes (quoting a value, renaming a misspelled key), never one that touches a key's class, a secret, guards, allow, expect_errors or a proof fact")
		fs.BoolVar(&o.dryRun, "dry-run", false, "with --fix, print the fixes and config check's findings on the fixed config, write nothing, and exit as config check would")
	case "expand":
		fs.BoolVar(&o.withMap, "map", false, "print the source map (JSON Pointer to file:line:col) instead of the document")
	case "flatten":
		fs.StringVar(&o.out, "o", "sax.flat.yaml", "the flattened config's file name, in the config's folder; its line map goes beside it (.map.json)")
	case "pack":
		fs.StringVar(&o.out, "o", "sax-assets", "the folder the archives and assets.json go in")
		fs.BoolVar(&o.packAll, "all", false, "also the setup and grading folders, which only a local run reads")
	case "schema":
		fs.BoolVar(&o.v1, "v1", false, "the schema of v1 config suites")
	default:
		return nil, false
	}
	return fs, true
}

// runConfigCmd is sax-check config: the v2 format's commands.
func runConfigCmd(args []string, stdout, stderr io.Writer) int {
	// Help first, whatever follows it (sax-check --format json config -h passes the format on).
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprintln(stdout, configUsage)
		return 0
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, configUsage)
		return 2
	}
	sub, args := args[0], args[1:]
	var o configCmdOpts
	fs, ok := configFlagSet(sub, &o)
	if !ok {
		fmt.Fprintln(stderr, configUsage)
		return 2
	}
	fs.SetOutput(stderr)
	config, format, out := &o.config, &o.format, &o.out
	withMap, fix, dryRun, packAll := &o.withMap, &o.fix, &o.dryRun, &o.packAll
	if sub == "schema" {
		if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
			return code
		}
		if fs.NArg() > 0 {
			fmt.Fprintln(stderr, configUsage)
			return 2
		}
		if o.v1 {
			stdout.Write(saxconfig.Schema())
		} else {
			stdout.Write(configv2.Schema())
		}
		return 0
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
			if code := configFix(path, *dryRun, *format, stdout, stderr); code != 0 || *dryRun || *format == "json" {
				return code
			}
		}
		return configCheck(path, *format, stdout, stderr)
	case "expand":
		exp, ds, code := expandOrSay(path, *format, stdout, stderr)
		if exp == nil {
			return code
		}
		// Under --format json, one object on stdout: the document (or the map) and the
		// warnings beside it, which a reader of stdout alone would otherwise never see. In
		// text, the document as it is, and the warnings on stderr (nothing when clean).
		asJSON := *format == "json"
		if len(ds) > 0 && !asJSON {
			printDiagnostics(ds, *format, stderr)
		}
		warnings := ds
		if warnings == nil {
			warnings = configv2.Diagnostics{}
		}
		if *withMap {
			m := map[string]string{}
			for _, p := range exp.Pointers() {
				m[p] = exp.SourceMap[p].String()
			}
			assets := exp.Assets
			if assets == nil {
				assets = []configv2.Asset{}
			}
			out := map[string]any{"digest": exp.Digest, "defaults_rev": configv2.DefaultsRev, "sax_rev": exp.SaxRev,
				"assets": assets, "map": m, "origins": exp.Origins}
			if asJSON {
				out["warnings"] = warnings
			}
			printJSON(stdout, out)
			return 0
		}
		if asJSON {
			printJSON(stdout, map[string]any{"document": json.RawMessage(exp.Document), "warnings": warnings})
			return 0
		}
		stdout.Write(exp.Document)
		return 0
	case "pack":
		return configPack(path, *out, *packAll, *format, stdout, stderr)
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
var loadCodeRE = regexp.MustCompile(`(?s)^([VW]-[A-Z][A-Z0-9-]+) (.*)$`)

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
	return append(ds, downstreamDiagnostics(path, v)...)
}

// downstreamDiagnostics are what the loaders past the v2 reader find in the config at path (v
// its version): the v1 loader's problems and warnings, the folders' findings, sax-check's own
// fields (the pick study among them), and the config's tests. Each has its own code (a V- or
// W- code at the start of its message, else V-LOAD, W-LOAD, V-FOLDER, V-CONFIG, V-TEST); its
// file is always a file (the root's, or for a v2 config the file, line and column the
// expansion's source map gives), and its path the logical place (the expansion's pointer, or
// the field a loader named), never the other way round.
func downstreamDiagnostics(path string, v int) configv2.Diagnostics {
	var ds configv2.Diagnostics
	c, err := saxconfig.Open(path, nil)
	if err != nil {
		var ps saxconfig.Problems
		if errors.As(err, &ps) {
			for _, p := range ps {
				ds = append(ds, problemDiagnostic(p, "V-LOAD", configv2.Error, path, nil))
			}
		} else {
			ds = append(ds, configv2.Diagnostic{File: filepath.Base(path), Code: "V-LOAD", Level: configv2.Error, Message: err.Error()})
		}
		return ds
	}
	exp := c.Expansion
	for _, w := range c.Warnings {
		if v == 2 && strings.HasPrefix(w.Message, "W-") && !strings.Contains(w.Path, "(expanded ") {
			continue // the v2 finding, listed above
		}
		ds = append(ds, problemDiagnostic(w, "W-LOAD", configv2.Warning, path, exp))
	}
	for _, f := range c.Findings {
		ds = append(ds, problemDiagnostic(f, "V-FOLDER", configv2.Error, path, exp))
	}
	// What a run refuses before it starts for the world's own mistakes (a credential's placements,
	// its scope, the exercise): record would refuse the case for them, so config check does.
	if c.Suite != nil {
		cs := saxhook.Suite(c.Suite)
		for i, ci := range cs.Cases {
			where := fmt.Sprintf("cases[%d]", i)
			if exp != nil {
				where = fmt.Sprintf("/cases/%d", i)
			}
			for _, f := range cs.Engine.WorldFindings(suite.CaseRef{ID: ci.ID}, filepath.Dir(path)) {
				f = strings.TrimPrefix(f, ci.ID+": ") // the path places it
				ds = append(ds, problemDiagnostic(saxconfig.Problem{Path: where, Message: "record refuses " + ci.ID + ": " + f}, "V-RUN-REFUSED", configv2.Error, path, exp))
			}
		}
	}
	// sax-check's own fields: the pick study's repo among them. Its problems are the config's,
	// placed by the field the loader names ("pick.repo: ...").
	if vc, err := LoadConfig(path); err != nil {
		msg := strings.TrimPrefix(err.Error(), path+": ")
		code := "V-CONFIG"
		if m := loadCodeRE.FindStringSubmatch(msg); m != nil {
			code, msg = m[1], m[2]
		}
		ds = append(ds, problemDiagnostic(saxconfig.Problem{Path: fieldPointer(msg), Message: code + " " + msg}, "V-CONFIG", configv2.Error, path, exp))
	} else if vc.Pick != nil && vc.guardsLeft != nil {
		ds = append(ds, configv2.Diagnostic{File: filepath.Base(path), Code: "W-PREFERENCE-GUARDS", Level: configv2.Warning,
			Message: "sax test pick refuses this config: its guards are in the config-suite form, which the pick study's runs don't apply",
			Fix:     "keep the pick study in a config of its own, without those guards (its runs carry no key)"})
	}
	for _, r := range append(c.RunTests(), c.RunGuardTests()...) {
		if len(r.Failures) > 0 {
			ds = append(ds, problemDiagnostic(saxconfig.Problem{Path: r.Path, Message: fmt.Sprintf("the test %q fails: %s", r.Name, strings.Join(r.Failures, "; "))},
				"V-TEST", configv2.Error, path, exp))
		}
	}
	return ds
}

// v2PlaceRE is a problem's place in a v2 config (saxconfig's inV2): "file:line:col (expanded
// pointer)".
var v2PlaceRE = regexp.MustCompile(`^(.+):(\d+):(\d+) \(expanded (.*)\)$`)

// fieldRE is a field a loader's message starts with: "pick.prompts[0].id: ...".
var fieldRE = regexp.MustCompile(`^([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*|\[\d+\])*): `)

// fieldPointer is the JSON Pointer of the field msg starts with (pick.prompts[0] is
// /pick/prompts/0), "" when it starts with none.
func fieldPointer(msg string) string {
	m := fieldRE.FindStringSubmatch(msg)
	if m == nil {
		return ""
	}
	return "/" + strings.NewReplacer(".", "/", "[", "/", "]", "").Replace(m[1])
}

// problemDiagnostic is a downstream problem as a finding: its own code when its message starts
// with one (else code). Its file is a file: the one its v2 place names, else, for a pointer into
// a v2 config's expansion (exp), the place the source map gives the pointer or the nearest
// one above it, else the config's root file. Its path is the logical place (the pointer, or
// whatever else the loader named).
func problemDiagnostic(p saxconfig.Problem, code string, level configv2.Level, path string, exp *configv2.Expansion) configv2.Diagnostic {
	d := configv2.Diagnostic{File: filepath.Base(path), Code: code, Level: level, Message: p.Message, Path: p.Path}
	if m := loadCodeRE.FindStringSubmatch(p.Message); m != nil {
		d.Code, d.Message = m[1], m[2] // a check's own code ("V-H2H-BARE pick.head_to_head[0]: ...")
	}
	if m := v2PlaceRE.FindStringSubmatch(p.Path); m != nil {
		d.File, d.Path = m[1], m[4]
		d.Line, _ = strconv.Atoi(m[2])
		d.Col, _ = strconv.Atoi(m[3])
	} else if pos, ok := placeOf(exp, p.Path); ok {
		d.File, d.Line, d.Col = pos.File, pos.Line, pos.Col
	}
	return d
}

// placeOf is where the v2 config wrote the expansion's pointer ptr, or the nearest pointer above
// it the source map holds; false for a v1 config (exp nil) or anything that isn't a pointer.
func placeOf(exp *configv2.Expansion, ptr string) (configv2.Pos, bool) {
	if exp == nil || !strings.HasPrefix(ptr, "/") {
		return configv2.Pos{}, false
	}
	for p := ptr; p != ""; p = p[:strings.LastIndexByte(p, '/')] {
		if pos, ok := exp.SourceMap[p]; ok && pos.File != "" {
			return pos, true
		}
	}
	return configv2.Pos{}, false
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
// map from each of its lines to where the line's value was written. The config is loaded first
// as any command loads it (its folders resolved and digested, the v1 loader's check too), and
// the flattened file is loaded against the same folder: it's written only when it expands, and
// digests, exactly as the config does. It never writes over a file of the config, a link, or a
// file flatten didn't write; both files are staged, then renamed into place.
func configFlatten(path, out, format string, stdout, stderr io.Writer) int {
	exp, ds := configv2.Load(path)
	if exp == nil {
		printDiagnostics(ds, format, stdout)
		return 1
	}
	if down := downstreamDiagnostics(path, 2); down.HasErrors() {
		printDiagnostics(append(ds, down...), format, stdout)
		return 1
	}
	src := exp.Source
	if strings.ContainsAny(out, `/\`) || out == "" || out == "." || out == ".." || !strings.HasSuffix(out, ".yaml") {
		fmt.Fprintln(stderr, "-o: a .yaml file name in the config's folder (sax.flat.yaml)")
		return 2
	}
	mapName := configv2.FlatMapName(out)
	for _, name := range []string{out, mapName} {
		for _, f := range src.Files {
			if strings.EqualFold(f.Name, name) {
				fmt.Fprintf(stderr, "-o: %s is one of the config's own files\n", name)
				return 2
			}
		}
		for _, n := range configNames {
			if strings.EqualFold(n, name) {
				fmt.Fprintf(stderr, "-o: %s is a config's name: flattened, it would be found in its place\n", name)
				return 2
			}
		}
	}
	doc, lines := configv2.Flatten(src)
	// The flattened file must load, against the config's own folder, as the config does.
	flat, fds := configv2.LoadFlat(src.Dir, out, doc)
	if flat == nil || !bytes.Equal(flat.Document, exp.Document) || flat.Digest != exp.Digest {
		fmt.Fprintln(stderr, "the flattened file doesn't expand as the config does; nothing was written")
		for _, d := range fds {
			fmt.Fprintln(stderr, d.String())
		}
		return 1
	}
	var m bytes.Buffer
	enc := json.NewEncoder(&m)
	enc.SetIndent("", "  ")
	_ = enc.Encode(configv2.FlatMap{File: out, Digest: exp.Digest, FileSHA256: configv2.FlatFileDigest(doc), Lines: lines})
	if err := writeFlat(src, out, doc, mapName, m.Bytes()); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	yamlPath, mapPath := filepath.Join(src.Dir, out), filepath.Join(src.Dir, mapName)
	if format == "json" {
		printJSON(stdout, map[string]any{"config": yamlPath, "map": mapPath, "digest": exp.Digest})
		return 0
	}
	fmt.Fprintf(stdout, "wrote %s and %s\n", yamlPath, mapPath)
	return 0
}

// writeFlat writes the flattened config and its map in the config's folder, through a root on
// it: each target that exists must be a plain file and not one of the config's files under
// another name; the flattened file is written over only as the pair flatten wrote and nobody
// changed since (its header, and a map recording its digest: configv2.FlatPair), the map only
// when it names the file. Both are written to new files no more readable than the config's own
// files or the ones they replace, synced and closed, before either is renamed into place, the
// map first. A target is never opened for writing, so a hard link to it elsewhere is never
// written through.
func writeFlat(src *configv2.Source, out string, doc []byte, mapName string, mapDoc []byte) (err error) {
	root, err := os.OpenRoot(src.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// The files' mode: no more readable than any of the config's files, or than what they
	// replace (and, as for any new file, the umask's).
	perm := fs.FileMode(0o644)
	var sources []os.FileInfo
	for _, f := range src.Files {
		if fi, err := root.Stat(filepath.FromSlash(f.Name)); err == nil {
			sources = append(sources, fi)
			perm &= fi.Mode().Perm()
		}
	}
	existing := map[string][]byte{}
	for _, name := range []string{out, mapName} {
		fi, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a plain file: not writing over it (nothing written)", name)
		}
		if slices.ContainsFunc(sources, func(s os.FileInfo) bool { return os.SameFile(s, fi) }) {
			return fmt.Errorf("%s is one of the config's own files: not writing over it (nothing written)", name)
		}
		perm &= fi.Mode().Perm()
		b, err := readHead(root, name, configv2.MaxTotalBytes+1)
		if err != nil {
			return fmt.Errorf("%s can't be read: %w (nothing written)", name, err)
		}
		existing[name] = b
	}
	if old, ok := existing[out]; ok {
		if m, ok := existing[mapName]; !ok || !configv2.FlatPair(out, old, m) {
			return fmt.Errorf("%s is there and config flatten didn't write it, or it changed since (its map, %s, records what flatten wrote): move it, or name another file with -o (nothing written)", out, mapName)
		}
	} else if m, ok := existing[mapName]; ok && !flatMapFor(m, out) {
		return fmt.Errorf("%s is there and config flatten didn't write it: move it, or name another file with -o (nothing written)", mapName)
	}
	perm |= 0o600
	tag := randomTag()
	temps := map[string]string{out: "." + out + ".sax-flatten-" + tag, mapName: "." + mapName + ".sax-flatten-" + tag}
	defer func() {
		for _, t := range temps {
			_ = root.Remove(t)
		}
	}()
	for name, b := range map[string][]byte{out: doc, mapName: mapDoc} {
		f, err := root.OpenFile(temps[name], os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
		if err != nil {
			return fmt.Errorf("staging %s: %w (nothing written)", name, err)
		}
		_, werr := f.Write(b)
		serr := f.Sync()
		if cerr := f.Close(); werr != nil || serr != nil || cerr != nil {
			return fmt.Errorf("staging %s: %w (nothing written)", name, errors.Join(werr, serr, cerr))
		}
	}
	if err := root.Rename(temps[mapName], mapName); err != nil {
		return fmt.Errorf("writing %s: %w (nothing written)", mapName, err)
	}
	delete(temps, mapName)
	if err := root.Rename(temps[out], out); err != nil {
		return fmt.Errorf("wrote %s, but not %s: %w; the map no longer matches it: move both and run config flatten again", mapName, out, err)
	}
	delete(temps, out)
	return nil
}

// flatMapFor reports whether b is a map config flatten wrote for the file out (with no file
// beside it to check it against).
func flatMapFor(b []byte, out string) bool {
	var m configv2.FlatMap
	return json.Unmarshal(b, &m) == nil && m.File == out && m.Digest != "" && m.FileSHA256 != "" && m.Lines != nil
}

// readHead reads at most limit bytes of the plain file name inside root.
func readHead(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|oNonblock|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a plain file", name)
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// randomTag is a short random name part for a staged file.
func randomTag() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
