//go:build !unix

package saxasset

// Where there are no FIFOs or O_NOFOLLOW, the walk's own type checks stand alone.
const (
	oNonblock = 0
	oNoFollow = 0
)
