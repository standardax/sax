package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
)

// The proxy's container takes no host path. Its files live in an anonymous volume at proxyRoot,
// on the Docker daemon's machine (which needn't be this one), removed with the container: the
// binary, its out_dir and the proxy mounts are copied in before it starts, and what the host
// reads of out_dir, and the writable proxy mounts at Stop, are copied out (docker cp, which reads
// a stopped container's volume too).

// ProxyOutDir is the proxy's out_dir in its environment, for every backend: the runner's config
// names it, and the Docker backend refuses a config that names another.
const ProxyOutDir = proxyRoot + "/out"

const (
	proxyRoot   = "/sax"                   // the proxy's volume
	proxyBinary = proxyRoot + "/sax-proxy" // copied in, root's, 0755
	// proxyUID is the proxy's user in its container: nobody, owning only out_dir and the
	// writable proxy mounts.
	proxyUID = 65534
	// maxProxyFile is the most ReadProxyFile reads of one file.
	maxProxyFile = int64(512 << 20)
	// IncompleteSuffix names what Stop copied of a proxy file before the copy failed: kept for
	// whoever reads the run folder, never under the file's own name.
	IncompleteSuffix = ".incomplete"
)

// copyIdle is how long a copy out of the proxy's container may go without a byte before it's
// abandoned: a hung docker. It's no bound on the copy's length, which a big requests.jsonl
// over a remote daemon can make minutes long (the caller's context bounds that).
var copyIdle = time.Minute

// errStalled is the cause of a copy abandoned after copyIdle without a byte.
var errStalled = errors.New("no data for too long")

// cpOut runs docker cp container:src - and hands its tar to read; the copy is abandoned once
// copyIdle passes without a byte. It returns read's error and docker's (with its stderr).
func cpOut(ctx context.Context, container, src string, read func(io.Reader) error) (rerr, werr error, stderr string) {
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(cctx, "docker", "cp", container+":"+src, "-")
	ownGroup(cmd)
	var se bytes.Buffer
	cmd.Stderr = &se
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err, ""
	}
	if err := cmd.Start(); err != nil {
		return nil, err, ""
	}
	t := time.AfterFunc(copyIdle, func() { cancel(errStalled) })
	defer t.Stop()
	in := &idleReader{r: stdout, t: t}
	rerr = read(in)
	if rerr != nil {
		cancel(rerr) // what's left isn't read: the copy stops
	} else {
		_, _ = io.Copy(io.Discard, in) // a tar's trailing padding
	}
	werr = cmd.Wait()
	switch cause := context.Cause(cctx); {
	case errors.Is(cause, errStalled):
		werr = fmt.Errorf("%w (%s)", errStalled, copyIdle)
	case rerr != nil && cause == rerr && strings.TrimSpace(se.String()) == "":
		werr = nil // stopped for read's error, not docker's own failure
	}
	return rerr, werr, strings.TrimSpace(se.String())
}

// idleReader pushes its timer back with every byte read.
type idleReader struct {
	r io.Reader
	t *time.Timer
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.t.Reset(copyIdle)
	}
	return n, err
}

// CheckOutDir refuses a proxy config whose out_dir isn't ProxyOutDir: the host would find none
// of its files.
func CheckOutDir(config []byte) error {
	var c struct {
		OutDir string `json:"out_dir"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return fmt.Errorf("sandbox: proxy config: %w", err)
	}
	if c.OutDir != ProxyOutDir {
		return fmt.Errorf("sandbox: proxy config: out_dir %q: want %s", c.OutDir, ProxyOutDir)
	}
	return nil
}

// fillProxy copies the proxy's binary, an empty out_dir and the proxy mounts into its created
// container's volume.
func fillProxy(ctx context.Context, container, bin string, mounts []Mount) error {
	err := cpIn(ctx, container, proxyRoot, false, func(w io.Writer) error {
		tw := tar.NewWriter(w)
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: path.Base(ProxyOutDir) + "/", Mode: 0o700, Uid: proxyUID, Gid: proxyUID}); err != nil {
			return err
		}
		return tw.Close()
	})
	if err != nil {
		return fmt.Errorf("sandbox: making the proxy's out_dir: %w", err)
	}
	if err := copyTree(ctx, container, proxyRoot, bin, path.Base(proxyBinary), OwnedByRoot, 0, 0, false); err != nil {
		return err
	}
	for _, m := range mounts {
		own, uid := OwnedByAgent, proxyUID // the proxy's to write
		if m.ReadOnly {
			own, uid = OwnedByRoot, 0
		}
		if err := copyTree(ctx, container, proxyRoot, m.Host, strings.TrimPrefix(m.Container, proxyRoot+"/"), own, uid, uid, false); err != nil {
			return err
		}
	}
	return nil
}

// WriteHostSpend replaces the proxy's HostSpendFile with b (Instance.WriteHostSpend).
func (s *Sandbox) WriteHostSpend(ctx context.Context, b []byte) error {
	if s.proxy == "" || s.saved.Load() {
		return fmt.Errorf("sandbox: the proxy isn't running")
	}
	return cpIn(ctx, s.proxy, path.Dir(HostSpendFile), false, func(w io.Writer) error {
		tw := tar.NewWriter(w)
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path.Base(HostSpendFile), Mode: 0o444, Size: int64(len(b))}); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
		return tw.Close()
	})
}

// readProxyOut reads out_dir/name from the proxy's container, running or stopped:
// fs.ErrNotExist while the proxy hasn't written it.
func readProxyOut(ctx context.Context, container, name string) ([]byte, error) {
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return nil, fmt.Errorf("sandbox: %q isn't a file name", name)
	}
	var b []byte
	rerr, err, msg := cpOut(ctx, container, ProxyOutDir+"/"+name, func(r io.Reader) error {
		var err error
		b, err = oneFile(r, name)
		return err
	})
	if err != nil {
		if cpPathMissing(msg) {
			return nil, fmt.Errorf("sandbox: the proxy's %s: %w", name, fs.ErrNotExist)
		}
		return nil, fmt.Errorf("sandbox: reading the proxy's %s: %v: %s", name, err, msg)
	}
	if rerr != nil {
		return nil, fmt.Errorf("sandbox: reading the proxy's %s: %w", name, rerr)
	}
	return b, nil
}

// oneFile is the content of a tar holding one regular file named name, at most maxProxyFile.
func oneFile(r io.Reader, name string) ([]byte, error) {
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if h.Typeflag != tar.TypeReg || path.Clean(h.Name) != name {
		return nil, fmt.Errorf("not a regular file")
	}
	if h.Size > maxProxyFile {
		return nil, fmt.Errorf("larger than %d bytes", maxProxyFile)
	}
	return io.ReadAll(io.LimitReader(tr, h.Size))
}

// errProxyOutGone is saveProxyOut's error when the proxy's container (or its out_dir) isn't there:
// nothing to save, which for a proxy that started means its files were lost. It never wraps
// fs.ErrNotExist: a reader must not take the files it held for files never written.
var errProxyOutGone = errors.New("sandbox: the proxy's container or its out_dir was gone when its files were saved")

// saveProxyOut copies the proxy's out_dir to the host's dir: its regular files, never the
// SecretFiles (real tokens). A container (or out_dir) that isn't there has nothing to save
// (errProxyOutGone). A file is written under its own name only once it's whole: one whose copy
// failed is left as name+IncompleteSuffix, and the error names it.
func saveProxyOut(ctx context.Context, container, dir string) error {
	serr, err, msg := cpOut(ctx, container, ProxyOutDir, func(r io.Reader) error { return writeProxyFiles(r, dir) })
	if err != nil {
		if serr == nil && (cpPathMissing(msg) || cpContainerGone(msg)) {
			return errProxyOutGone
		}
		if serr != nil {
			return fmt.Errorf("sandbox: saving the proxy's files: %v: %s: %w", err, msg, serr)
		}
		return fmt.Errorf("sandbox: saving the proxy's files: %v: %s", err, msg)
	}
	if serr != nil {
		return fmt.Errorf("sandbox: saving the proxy's files: %w", serr)
	}
	return nil
}

// writeProxyFiles writes a tar of out_dir's regular files, directly below it, to dir (through an
// os.Root, replacing what's there), but never the SecretFiles; anything else is left out.
func writeProxyFiles(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	top := path.Base(ProxyOutDir)
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := below(top, h.Name)
		if !ok {
			return fmt.Errorf("%q isn't below %q", h.Name, top)
		}
		if rel == "" || strings.Contains(rel, "/") || h.Typeflag != tar.TypeReg || SecretFile(rel) {
			continue
		}
		if h.Size > maxProxyFile {
			return fmt.Errorf("%s is larger than %d bytes", rel, maxProxyFile)
		}
		if err := saveWhole(root, rel, tr, h.Size); err != nil {
			return err
		}
	}
}

// saveWhole writes size bytes of r to rel in root, replacing what's there, through a temporary
// name: rel appears only once all of them are written. A copy cut short is left as
// rel+IncompleteSuffix, and its error names it; a whole copy already at rel is kept then, and
// replaced only by the rename of a whole one.
func saveWhole(root *os.Root, rel string, r io.Reader, size int64) error {
	part, inc := "."+rel+".part", rel+IncompleteSuffix
	for _, f := range []string{part, inc} {
		if err := root.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	err := writeFile(root, part, r, 0o600)
	if err == nil {
		if st, serr := root.Stat(part); serr != nil {
			err = serr
		} else if st.Size() != size {
			err = fmt.Errorf("%d of %d bytes", st.Size(), size)
		}
	}
	if err != nil {
		if rerr := root.Rename(part, inc); rerr != nil {
			_ = root.Remove(part)
			return fmt.Errorf("%s cut short: %w", rel, err)
		}
		return fmt.Errorf("%s cut short (what was copied is %s): %w", rel, inc, err)
	}
	return root.Rename(part, rel)
}
