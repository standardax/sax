package modal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/sandbox"
)

// copyIn copies host (a file, or a directory's contents) to dst, an absolute path in the
// container ex runs in, owned as own says (uid and gid: the agent's, for OwnedByAgent): the tar
// internal/sandbox writes for Docker, streamed into tar run as root there, in chunks. Missing
// parents are made, root's; dst takes host's place (a directory merges into one already there).
func copyIn(ctx context.Context, ex execFn, host, dst string, own sandbox.CopyOwner, uid, gid int) error {
	if !path.IsAbs(dst) || path.Clean(dst) != dst || dst == "/" {
		return fmt.Errorf("modal: copying into %q: want a clean absolute path below /", dst)
	}
	if own != sandbox.OwnedByAgent {
		uid, gid = 0, 0
	}
	pr, pw := io.Pipe()
	werr := make(chan error, 1)
	go func() {
		err := sandbox.WriteTree(pw, host, strings.TrimPrefix(dst, "/"), own, uid, gid)
		pw.CloseWithError(err)
		werr <- err
	}()
	untar := rootSh(`exec tar -x -f - -C / --same-permissions --same-owner --numeric-owner`)
	untar.stdin = pr
	res, err := run(ctx, ex, untar)
	pr.CloseWithError(io.ErrClosedPipe)
	if wErr := <-werr; wErr != nil && !errors.Is(wErr, io.ErrClosedPipe) {
		return fmt.Errorf("modal: copying %s to %s: %w", filepath.Base(host), dst, wErr)
	}
	if err != nil {
		return fmt.Errorf("modal: copying %s to %s: %w", filepath.Base(host), dst, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("modal: copying %s to %s: tar exit %d: %s", filepath.Base(host), dst, res.ExitCode, stderrOf(res))
	}
	return nil
}

// copyOut copies p (a file, or a directory's contents) out of the container ex runs in, to host:
// tar run as root there, read by internal/sandbox's ExtractTree, which keeps every entry inside
// host and skips (and counts) what isn't a regular file, a directory or a link.
func copyOut(ctx context.Context, ex execFn, p, host string, omit func(string) bool) (skipped int, err error) {
	clean := path.Clean(p)
	if !path.IsAbs(clean) || clean == "/" {
		return 0, fmt.Errorf("modal: copying %q out: want an absolute path below /", p)
	}
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		return 0, err
	}
	pr, pw := io.Pipe()
	type result struct {
		n   int
		err error
	}
	// A copy that can't be extracted (too big, a bad entry) stops the tar, never read to its end.
	tctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan result, 1)
	go func() {
		n, err := sandbox.ExtractTreeOmitting(pr, host, path.Base(clean), omit)
		if err != nil {
			cancel(err)
			pr.CloseWithError(err) // tar's writes fail at once
		} else {
			_, _ = io.Copy(io.Discard, pr) // a tar's trailing padding
		}
		done <- result{n, err}
	}()
	// GNU tar archives a link as a link and a FIFO or device as an entry, without opening it.
	tar := rootSh(`exec tar -c -f - --format=pax -C "$1" -- "$2"`, path.Dir(clean), path.Base(clean))
	tar.stdout = pw
	res, rerr := run(tctx, ex, tar)
	pw.Close()
	x := <-done
	if x.err != nil {
		if se := stderrOf(res); se != "" {
			return x.n, fmt.Errorf("modal: copying %s out: %w (tar: %s)", p, x.err, se)
		}
		return x.n, fmt.Errorf("modal: copying %s out: %w", p, x.err)
	}
	if rerr != nil {
		return x.n, fmt.Errorf("modal: copying %s out: %w", p, rerr)
	}
	// tar's exit 1 is a file that changed while it was read: the copy still stands. Any other
	// (a negative one: killed, or no code) doesn't.
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return x.n, fmt.Errorf("modal: copying %s out: tar exit %d: %s", p, res.ExitCode, stderrOf(res))
	}
	return x.n, nil
}
