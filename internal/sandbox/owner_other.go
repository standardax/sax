//go:build !unix

package sandbox

import (
	"errors"
	"os"
)

var errNoFlock = errors.New("sandbox: no file locks on this platform")

// Without file locks, a run's owner can't be told alive: the deadline and the age decide.
func lockFile(*os.File) error         { return errNoFlock }
func lockHeld(*os.File) (bool, error) { return false, errNoFlock }
