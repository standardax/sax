package runner

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
)

// A candidate's files (sax's -files <host>=<dest>): a host folder or file placed in the agent's
// environment before Prepare, so they're part of the starting workspace (the start snapshot), never
// the agent's edits. They go only where an agent's own files are, /work and /home/agent, or in
// OverridesBin, root's and first on the agent's PATH, for a CLI wrapper. Every file is read through
// an os.Root at the host path, so nothing in it leads elsewhere (the path itself may sit below
// symlinked folders, as /tmp does on macOS: it's the operator's choice); symlinks, FIFOs, sockets, devices,
// .git folders and files and files over MaxFileSize are refused, and so is a file holding a value shaped like
// a key, matching the product's key patterns, or one of the run's real values in any form the
// redactor knows. What's scanned is what's copied: the files are staged once, scanned, and the
// staged copy goes to the agent's container only (sandbox.Spec.Mounts), never the proxy's.

// File is one -files: Host, an absolute host path (a folder, whose contents merge at Dest, or a
// file, placed at Dest), and Dest, a clean absolute path in the agent's environment under one of
// FileRoots.
type File struct {
	Host, Dest string
}

// OverridesBin is the folder for a candidate's executables: root's (0755), first on the agent's
// PATH, also in login shells, whenever a candidate puts files there.
const OverridesBin = "/usr/local/overrides/bin"

// overridesProfile puts OverridesBin first on a login shell's PATH (Debian's /etc/profile resets
// PATH, and Codex runs commands in login shells).
const overridesProfile = "/etc/profile.d/overrides-path.sh"

// FileRoots are where a candidate's files may go.
var FileRoots = []string{sandbox.AgentWork, sandbox.AgentHome, OverridesBin}

// MaxFileSize is the largest candidate file.
const MaxFileSize = 32 << 20

// placedFile is one file to place: its path in the agent's environment, content and whether it's
// executable.
type placedFile struct {
	dest string
	data []byte
	exec bool
}

// checkDest refuses a destination outside FileRoots, with .. in it, or not clean and absolute.
func checkDest(d string) error {
	if strings.Contains("/"+d+"/", "/../") {
		return fmt.Errorf("-files: the destination %s has .. in it", d)
	}
	if !path.IsAbs(d) || path.Clean(d) != d {
		return fmt.Errorf("-files: the destination %q isn't a clean absolute path", d)
	}
	for _, root := range FileRoots {
		if d == root || strings.HasPrefix(d, root+"/") {
			return nil
		}
	}
	return fmt.Errorf("-files: the destination %s is outside where candidate files go (%s)", d, strings.Join(FileRoots, ", "))
}

// readFiles reads f's files: Host's regular files, through an os.Root at it (at its folder, for a
// file), each at its path under Dest.
func readFiles(f File) ([]placedFile, error) {
	if err := checkDest(f.Dest); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(f.Host)
	if err != nil {
		return nil, fmt.Errorf("-files: %w", err)
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("-files: %s is a symlink: pass the folder or file itself", f.Host)
	case fi.Name() == ".git" || path.Base(f.Dest) == ".git":
		return nil, fmt.Errorf("-files: %s is git's (.git): pass only the files to place", f.Host)
	case fi.Mode().IsRegular() && slices.Contains(FileRoots, f.Dest):
		return nil, fmt.Errorf("-files: %s is a file, and %s is a folder: give the file's path under it", f.Host, f.Dest)
	case fi.Mode().IsRegular():
		root, err := os.OpenRoot(filepath.Dir(f.Host))
		if err != nil {
			return nil, fmt.Errorf("-files: %w", err)
		}
		defer root.Close()
		p, err := readOne(root, filepath.Base(f.Host), f.Host)
		if err != nil {
			return nil, err
		}
		p.dest = f.Dest
		return []placedFile{p}, nil
	case !fi.IsDir():
		return nil, fmt.Errorf("-files: %s is a FIFO, socket or device: only folders and regular files are placed", f.Host)
	}
	root, err := os.OpenRoot(f.Host)
	if err != nil {
		return nil, fmt.Errorf("-files: %w", err)
	}
	defer root.Close()
	var out []placedFile
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("-files: %w", err)
		}
		shown := filepath.Join(f.Host, filepath.FromSlash(p))
		switch t := d.Type(); {
		case d.Name() == ".git" && !t.IsDir():
			return fmt.Errorf("-files: %s is git's (.git): pass only the files to place", shown)
		case t.IsDir():
			if d.Name() == ".git" {
				return fmt.Errorf("-files: %s is a .git folder (its objects are compressed, so they can't be checked for secrets): pass a folder of only the files to place", shown)
			}
			return nil
		case t&fs.ModeSymlink != 0:
			return fmt.Errorf("-files: %s is a symlink: candidate files are regular files", shown)
		case !t.IsRegular():
			return fmt.Errorf("-files: %s is a FIFO, socket or device: candidate files are regular files", shown)
		}
		pf, err := readOne(root, p, shown)
		if err != nil {
			return err
		}
		pf.dest = path.Join(f.Dest, p)
		out = append(out, pf)
		return nil
	})
	return out, err
}

// readOne reads root's regular file name (shown in errors), at most MaxFileSize bytes. It's opened
// without blocking (a FIFO swapped in isn't waited on) and checked again once open.
func readOne(root *os.Root, name, shown string) (placedFile, error) {
	fh, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return placedFile{}, fmt.Errorf("-files: %w", err)
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return placedFile{}, fmt.Errorf("-files: %w", err)
	}
	if !st.Mode().IsRegular() {
		return placedFile{}, fmt.Errorf("-files: %s isn't a regular file", shown)
	}
	if st.Size() > MaxFileSize {
		return placedFile{}, fmt.Errorf("-files: %s is over %d MiB", shown, MaxFileSize>>20)
	}
	b, err := io.ReadAll(io.LimitReader(fh, MaxFileSize+1))
	if err != nil {
		return placedFile{}, fmt.Errorf("-files: %s: %w", shown, err)
	}
	if len(b) > MaxFileSize {
		return placedFile{}, fmt.Errorf("-files: %s is over %d MiB", shown, MaxFileSize>>20)
	}
	return placedFile{data: b, exec: st.Mode().Perm()&0o111 != 0}, nil
}

// scanner refuses a file holding a secret: a value shaped like a key (redact.KeyShapedRE), a match
// of one of the suite's registered secret formats, or any form of one of values (the run's real
// values). Its errors name the file and the kind of match, never the value.
type scanner struct {
	pats  []*regexp.Regexp
	reg   detect.Detector
	forms [][]byte
}

func newScanner(formats detect.Config, values []string) scanner {
	return newRunScanner(formats, values, nil)
}

// newRunScanner is newScanner that also searches for every form the run's redactor knows: a
// credential's parts as HTTP Basic pairs as well as each value's own forms.
func newRunScanner(formats detect.Config, values []string, rd *redact.Redactor) scanner {
	s := scanner{pats: []*regexp.Regexp{redact.KeyShapedRE}, reg: formats.Detector()}
	for _, f := range rd.Forms() {
		s.forms = append(s.forms, []byte(f))
	}
	for _, v := range values {
		if len(v) < 4 {
			continue
		}
		for _, f := range redact.Forms(v) {
			s.forms = append(s.forms, []byte(f))
		}
	}
	return s
}

func (s scanner) scan(p placedFile) error {
	for _, f := range s.forms {
		if bytes.Contains(p.data, f) {
			return fmt.Errorf("-files: %s holds one of the run's real values: candidate files can't carry secrets", p.dest)
		}
	}
	for _, re := range s.pats {
		if re.Match(p.data) {
			return fmt.Errorf("-files: %s holds a value shaped like a key: candidate files can't carry secrets", p.dest)
		}
	}
	if s.reg != nil && len(s.reg.Detect(string(p.data), detect.Position{})) > 0 {
		return fmt.Errorf("-files: %s holds a value of a registered secret format: candidate files can't carry secrets", p.dest)
	}
	return nil
}

// collectFiles reads and scans every file of files, refusing two that land on one path.
func collectFiles(files []File, s scanner) ([]placedFile, error) {
	var out []placedFile
	seen := map[string]bool{}
	for _, f := range files {
		ps, err := readFiles(f)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			if seen[p.dest] {
				return nil, fmt.Errorf("-files: two candidate files go to %s", p.dest)
			}
			seen[p.dest] = true
			if strings.Contains(p.dest+"/", "/.git/") {
				return nil, fmt.Errorf("-files: %s is inside a .git folder: pass only the files to place", p.dest)
			}
			if err := s.scan(p); err != nil {
				return nil, err
			}
		}
		out = append(out, ps...)
	}
	return out, nil
}

// CheckFiles checks files as a run places them, without the run's real values (which only the
// run has): the destinations, what's in each folder, the sizes, and values shaped like a key or of
// one of the registered secret formats.
func CheckFiles(files []File, formats detect.Config) error {
	_, err := collectFiles(files, newScanner(formats, nil))
	return err
}

// usesOverrides says whether the run's candidate puts files in OverridesBin.
func (r *run) usesOverrides() bool {
	if r.spec.Replay == nil {
		return false
	}
	for _, f := range r.spec.Replay.Files {
		if f.Dest == OverridesBin || strings.HasPrefix(f.Dest, OverridesBin+"/") {
			return true
		}
	}
	return false
}

// withOverrides is path (the images' own when "") with OverridesBin first, once.
func withOverrides(p string) string {
	if p == "" {
		p = defaultPath
	}
	if p == OverridesBin || strings.HasPrefix(p, OverridesBin+":") || strings.HasPrefix(p, saxBin+":"+OverridesBin+":") {
		return p
	}
	// sax's own helpers (a reference run's sax-ref) stay first: a candidate's commands can't
	// shadow them.
	if rest, ok := strings.CutPrefix(p, saxBin+":"); ok {
		return saxBin + ":" + OverridesBin + ":" + rest
	}
	return OverridesBin + ":" + p
}

// candidateMounts stages the candidate's files in a new folder under tmp (the run folder) and returns the mounts
// placing them (the agent's container's), and how to remove the staging once the sandbox has
// copied them. A file landing on one of taken's paths (the run's own mounts) or replacing a file
// the harness's setup put in the home is refused.
func (r *run) candidateMounts(taken []sandbox.Mount, tmp string) ([]sandbox.Mount, func(), error) {
	none := func() {}
	if r.spec.Replay == nil || len(r.spec.Replay.Files) == 0 {
		return nil, none, nil
	}
	files, err := collectFiles(r.spec.Replay.Files, newRunScanner(r.spec.Formats, r.secrets(), r.redactor()))
	if err != nil {
		return nil, none, err
	}
	home := filepath.Join(r.runDir, "home")
	for _, p := range files {
		for _, m := range taken {
			if p.dest == m.Container || strings.HasPrefix(p.dest, strings.TrimSuffix(m.Container, "/")+"/") {
				return nil, none, fmt.Errorf("-files: %s is where the run puts its own files", p.dest)
			}
		}
		for _, o := range files {
			// A file can't be where another one's folder goes.
			if strings.HasPrefix(o.dest, p.dest+"/") {
				return nil, none, fmt.Errorf("-files: %s is a file, and %s would need it to be a folder", p.dest, o.dest)
			}
		}
		for _, m := range taken {
			if strings.HasPrefix(m.Container, strings.TrimSuffix(p.dest, "/")+"/") {
				return nil, none, fmt.Errorf("-files: %s is a file where the run puts its own files (%s)", p.dest, m.Container)
			}
		}
		if rel, ok := strings.CutPrefix(p.dest, sandbox.AgentHome+"/"); ok {
			if _, err := os.Lstat(filepath.Join(home, filepath.FromSlash(rel))); err == nil {
				return nil, none, fmt.Errorf("-files: %s would replace a file the harness's setup put in the home", p.dest)
			}
		}
	}
	stage, err := os.MkdirTemp(tmp, ".files-")
	if err != nil {
		return nil, none, err
	}
	cleanup := func() { _ = os.RemoveAll(stage) }
	fail := func(err error) ([]sandbox.Mount, func(), error) { cleanup(); return nil, none, err }
	for _, p := range files {
		dst := filepath.Join(stage, filepath.FromSlash(strings.TrimPrefix(p.dest, "/")))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fail(err)
		}
		mode := os.FileMode(0o644)
		if p.exec {
			mode = 0o755
		}
		if err := os.WriteFile(dst, p.data, mode); err != nil {
			return fail(err)
		}
		if err := os.Chmod(dst, mode); err != nil { // past the umask
			return fail(err)
		}
	}
	// Every folder the staging made, readable by the agent past a host umask of 0077 (MkdirAll's
	// 0755 is only asked for); the roots below take their own modes after.
	if err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == stage {
			return err
		}
		return os.Chmod(p, 0o755)
	}); err != nil {
		return fail(err)
	}
	var ms []sandbox.Mount
	for _, root := range []struct {
		container, like string
		readOnly        bool
	}{{sandbox.AgentWork, filepath.Join(r.runDir, "work"), false}, {sandbox.AgentHome, home, false}, {path.Dir(OverridesBin), "", true}} {
		host := filepath.Join(stage, filepath.FromSlash(strings.TrimPrefix(root.container, "/")))
		if _, err := os.Stat(host); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		// The folder itself takes the place of the one there: it keeps that one's mode.
		mode := os.FileMode(0o755)
		if fi, err := os.Stat(root.like); err == nil && root.like != "" {
			mode = fi.Mode().Perm()
		}
		if err := os.Chmod(host, mode); err != nil {
			return fail(err)
		}
		ms = append(ms, sandbox.Mount{Host: host, Container: root.container, ReadOnly: root.readOnly})
	}
	if r.usesOverrides() {
		prof := filepath.Join(stage, "overrides-path.sh")
		script := "# " + OverridesBin + " first on login shells' PATH\ncase \":$PATH:\" in *:" + OverridesBin + ":*) ;; *) PATH=" + OverridesBin + ":$PATH; export PATH ;; esac\n"
		if err := os.WriteFile(prof, []byte(script), 0o644); err != nil {
			return fail(err)
		}
		if err := os.Chmod(prof, 0o644); err != nil { // past the umask
			return fail(err)
		}
		ms = append(ms, sandbox.Mount{Host: prof, Container: overridesProfile, ReadOnly: true})
	}
	r.notes = append(r.notes, fmt.Sprintf("candidate files: %d placed before Prepare", len(files)))
	return ms, cleanup, nil
}
