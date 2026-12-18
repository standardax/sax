package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/standardax/sax/internal/prebuilt"
)

// buildProxy builds cmd/sax-proxy for Linux on the Docker host's architecture, in dir (where go
// build resolves sax's module), into the build cache (BuildCache), never a run folder. Runs of
// one invocation (repeats, parallel runs, pick studies) share one build per directory and
// architecture.
func buildProxy(ctx context.Context, dir string) (string, error) {
	return buildLinux(ctx, dir, "sax-proxy")
}

// BuildLinux builds cmd/<name> (sax-mcp-tap, for a local MCP server's sidecar) for Linux on the
// Docker host's architecture, in dir, into the build cache, as the proxy is built.
func BuildLinux(ctx context.Context, dir, name string) (string, error) {
	return buildLinux(ctx, dir, name)
}

// buildLinux builds cmd/<name> for Linux on the Docker host's architecture (buildProxy).
func buildLinux(ctx context.Context, dir, name string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.Architecture}}").Output()
	if err != nil {
		return "", fmt.Errorf("sandbox: reading the Docker host's architecture (docker info): %w", err)
	}
	var arch string
	switch a := strings.TrimSpace(string(out)); a {
	case "x86_64", "amd64":
		arch = "amd64"
	case "aarch64", "arm64":
		arch = "arm64"
	default:
		return "", fmt.Errorf("sandbox: the Docker host's architecture %q isn't amd64 or arm64, which sax builds its proxy for", a)
	}
	return BuildLinuxFor(ctx, dir, arch, name)
}

// BuildLinuxFor builds cmd/<name> for linux/arch in dir, where go build resolves sax's module,
// into sax's build cache (BuildGo), never a run folder. Builds in one process are shared, by
// directory, arch and command, while their binary is still there; a failed build isn't kept.
func BuildLinuxFor(ctx context.Context, dir, arch, name string) (string, error) {
	dir = buildIn(dir)
	key := dir + "|" + arch + "|" + name
	proxyBuilds.mu.Lock()
	defer proxyBuilds.mu.Unlock()
	// A release build carries the helpers (internal/prebuilt): no go build, so no Go toolchain.
	// A carried helper that fails its sum is an error, never a reason to build another.
	if prebuilt.Available() {
		root := buildCacheRoot()
		if root == "" {
			return "", errors.New("sandbox: no folder for the carried helpers (no cache directory, and no temporary one)")
		}
		// Checked on every call (not remembered): what runs is what was just checked.
		bin, ok, err := prebuilt.Extract(filepath.Join(root, "prebuilt"), arch, name)
		if err != nil {
			return "", fmt.Errorf("sandbox: %w", err)
		}
		if !ok {
			return "", fmt.Errorf("sandbox: this sax-check carries its helpers but not %s for linux/%s; it builds nothing else", name, arch)
		}
		return bin, nil
	}
	if bin, ok := proxyBuilds.bins[key]; ok {
		if _, err := os.Stat(bin); err == nil {
			return bin, nil
		}
	}
	// -trimpath: a binary the agent's container runs carries no host path (the user's name).
	bin, err := BuildGo(ctx, dir, "linux", arch, name, []string{"-trimpath"})
	if err != nil {
		return "", err
	}
	if proxyBuilds.bins == nil {
		proxyBuilds.bins = map[string]string{}
	}
	proxyBuilds.bins[key] = bin
	return bin, nil
}

// buildCacheRoot is where BuildGo's builds and the carried helpers go: the user's cache
// directory's sax/build, or without one a folder of this process's own (0700, made once), never a
// shared, predictable one another user could plant a binary in. Tests replace it.
var buildCacheRoot = func() string {
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "sax", "build")
	}
	privateCache.once.Do(func() {
		privateCache.dir, _ = os.MkdirTemp("", "sax-build-*") // MkdirTemp makes it 0700
	})
	return privateCache.dir
}

// privateCache is buildCacheRoot's folder when the user has no cache directory.
var privateCache struct {
	once sync.Once
	dir  string
}

// BuildGo builds sax's cmd/<name> for goos/goarch in dir (where go build resolves sax's module),
// with flags before -o, into the build cache: outside every run folder, one folder per module
// directory and platform, and below it one per build's content, the binary keeping its name. A
// path never changes content once there: a build renamed into place while another process copies
// or runs an earlier one can only put the same bytes at the same path.
func BuildGo(ctx context.Context, dir, goos, goarch, name string, flags []string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	root := buildCacheRoot()
	if root == "" {
		return "", errors.New("sandbox: no folder to build in (no cache directory, and no temporary one)")
	}
	out := filepath.Join(root, hex.EncodeToString(sum[:6])+"-"+goos+"-"+goarch)
	if err := os.MkdirAll(out, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(out, ".build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	part := filepath.Join(tmp, name)
	args := append(append([]string{"build"}, flags...), "-o", part, "github.com/standardax/sax/cmd/"+name)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	// The user's GOFLAGS (-race, -mod=vendor) and go.work (GOWORK, or one in a folder above)
	// don't change what's built. A go.work in dir itself is the module's own, committed beside it:
	// a development checkout's (backends/modal's builds against the sax around it, whose go.mod
	// requires v0.0.0 until a release), so it's used.
	work := "off"
	if st, err := os.Lstat(filepath.Join(abs, "go.work")); err == nil && st.Mode().IsRegular() { // never a link to one elsewhere
		work = filepath.Join(abs, "go.work")
	}
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK="+work)
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building %s for %s/%s: %v: %s", name, goos, goarch, err, b)
	}
	b, err := os.ReadFile(part)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	final := filepath.Join(out, hex.EncodeToString(h[:8]))
	if err := os.MkdirAll(final, 0o700); err != nil {
		return "", err
	}
	bin := filepath.Join(final, name)
	if err := os.Rename(part, bin); err != nil {
		return "", err
	}
	return bin, nil
}

// proxyBuilds holds the Linux binaries built in this process (BuildLinuxFor), by directory, arch
// and command.
var proxyBuilds struct {
	mu   sync.Mutex
	bins map[string]string
}

// ErrNotRegular is ReadInRoot's error for a path that isn't a regular file (a FIFO, a device, a
// directory), or a symlink to one.
var ErrNotRegular = errors.New("not a regular file")

// ErrTooLarge is ReadInRoot's error for a file over its limit.
var ErrTooLarge = errors.New("file over the size limit")

// ReadInRoot reads the regular file rel (slash-separated) under dir, at most max bytes. It never
// leaves dir: os.Root refuses a ".." or a symlink (at rel or on the way) that resolves outside it,
// an absolute one included, and follows one that resolves inside it (a repository's own link). It
// refuses anything but a regular file (a FIFO is opened non-blocking and refused, so it can't hang
// the reader). The host reads every snapshot and every folder the agent can write this way: a link
// or a special file the agent planted can't make it read elsewhere, block or run out of memory.
func ReadInRoot(dir, rel string, max int64) ([]byte, error) {
	f, err := openInRoot(dir, rel, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	limit := max
	if limit < math.MaxInt64 {
		limit++ // one byte past max says it's too large
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s: %w (%d bytes)", rel, ErrTooLarge, max)
	}
	return b, nil
}

// OpenInRoot opens the regular file rel (slash-separated) under dir for reading, whatever its
// size, with ReadInRoot's confinement: never outside dir, only a regular file, a FIFO refused
// without blocking. It's for a reader that streams a file too big to hold in memory; the caller
// closes it.
func OpenInRoot(dir, rel string) (*os.File, error) {
	return openInRoot(dir, rel, math.MaxInt64)
}

func openInRoot(dir, rel string, max int64) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel = filepath.FromSlash(rel)
	st, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		// Resolved by the root: an error if it leads outside dir.
		if st, err = root.Stat(rel); err != nil {
			return nil, err
		}
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", rel, ErrNotRegular)
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s: %w (%d bytes)", rel, ErrTooLarge, max)
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	// It may have changed between the Lstat and the open (the agent's container writes the folder
	// as the host reads it): what was opened is checked again.
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s: %w", rel, ErrNotRegular)
	}
	return f, nil
}

// RemoveInRoot removes rel (slash-separated) under dir and everything below it, refusing to pass
// through a symlink on the way: each directory above rel must be a real directory inside dir. A
// symlink at rel itself is removed, never followed. A rel that doesn't exist is no error.
func RemoveInRoot(dir, rel string) error {
	if c := path.Clean(filepath.ToSlash(rel)); c == "." || c == "/" || rel == "" {
		return fmt.Errorf("RemoveInRoot: %q is the folder itself", rel)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := 1; i < len(parts); i++ {
		st, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i], "/")))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s: %s isn't a directory (a symlink is never followed)", rel, strings.Join(parts[:i], "/"))
		}
	}
	rel = filepath.FromSlash(rel)
	st, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return root.Remove(rel)
	}
	return root.RemoveAll(rel)
}
