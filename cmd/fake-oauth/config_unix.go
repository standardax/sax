//go:build unix

package main

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// readConfig reads the config file init wrote: a regular file (not a symlink), owned by this
// process's user and readable by it alone (0600), opened without following a link. A missing
// file is an os.IsNotExist error.
func readConfig(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, err
		}
		return nil, fmt.Errorf("opening the config: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("the config isn't a regular file")
	case !ok || int(st.Uid) != os.Geteuid():
		return nil, fmt.Errorf("the config isn't owned by this server's user")
	case fi.Mode().Perm() != 0o600:
		return nil, fmt.Errorf("the config's mode is %#o, not 0600", fi.Mode().Perm())
	}
	return io.ReadAll(io.LimitReader(f, 1<<20))
}
