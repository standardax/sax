package runner

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// World.SetupFiles: a directory of the suite (seed data, fixtures) at /setup for Prepare only. A
// bind mount can't be taken out of a running container, so the files are copied in instead, as
// root (readable by the agent's user, not writable), before Prepare, and removed as root once
// Prepare is done, before the first turn; a run whose files couldn't be removed stops there. The
// sandbox's Instance must run commands as root (sandbox.RootExecer).

// SetupDir is where World.SetupFiles are while Prepare runs.
const SetupDir = "/setup"

// putSetupFiles copies Spec.SetupFiles to SetupDir in the agent's environment.
func (r *run) putSetupFiles(sb sandbox.Instance) error {
	if r.spec.SetupFiles == "" {
		return nil
	}
	root, ok := sb.(sandbox.RootExecer)
	if !ok || !r.caps.RootExec {
		return fmt.Errorf("World.SetupFiles: the %s sandbox backend can't run commands as root, which putting them in and taking them out needs", r.spec.Sandbox)
	}
	dir := filepath.Join(r.spec.SuiteDir, r.spec.SetupFiles)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("World.SetupFiles: %s isn't a directory", r.spec.SetupFiles)
	}
	// The archive is streamed into the container as it's written, never held whole in memory.
	pr, pw := io.Pipe()
	tarErr := make(chan error, 1)
	go func() {
		err := tarDir(dir, pw)
		pw.CloseWithError(err)
		tarErr <- err
	}()
	// Root's commands by absolute path, PATH fixed (ExecRoot sets SystemEnv too): World.Env's PATH
	// may name a folder Prepare's packages or -files fill.
	script := "set -e; /bin/rm -rf " + SetupDir + "; /bin/mkdir -m 0755 " + SetupDir + "; /bin/tar -x -f - -C " + SetupDir +
		" --no-same-owner --no-same-permissions; /bin/chmod -R a+rX,go-w " + SetupDir
	res, err := root.ExecRoot(r.ctx, []string{"/bin/sh", "-c", script}, sandbox.ExecOptions{StdinStream: pr, Env: sandbox.SystemEnv()})
	_ = pr.CloseWithError(io.ErrClosedPipe) // a command that stopped reading early unblocks the writer
	if terr := <-tarErr; terr != nil && !errors.Is(terr, io.ErrClosedPipe) && err == nil {
		err = terr
	}
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	if err != nil {
		return fmt.Errorf("World.SetupFiles: copying them in: %w", err)
	}
	return nil
}

// removeSetupFiles removes SetupDir after Prepare, and checks it's gone.
func (r *run) removeSetupFiles(sb sandbox.Instance) error {
	if r.spec.SetupFiles == "" {
		return nil
	}
	root, ok := sb.(sandbox.RootExecer)
	if !ok || !r.caps.RootExec {
		return fmt.Errorf("World.SetupFiles: the sandbox backend can't run commands as root")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*time.Minute)
	defer cancel()
	res, err := root.ExecRoot(ctx, []string{"/bin/sh", "-c", "/bin/rm -rf " + SetupDir + " && [ ! -e " + SetupDir + " ]"}, sandbox.ExecOptions{Env: sandbox.SystemEnv()})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	if err != nil {
		return fmt.Errorf("World.SetupFiles: they couldn't be removed after Prepare, so the agent could read them: %w", err)
	}
	return nil
}

// tarDir writes a tar archive of dir's contents to w: directories and regular files. Symlinks are
// left out, as -files leaves them: root extracts this under /setup, and a link there could lead
// anywhere in the agent's container.
func tarDir(dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil // symlinks, sockets, devices, pipes
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
