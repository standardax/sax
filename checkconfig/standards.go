package checkconfig

import (
	"fmt"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

// CheckStandards refuses an unknown or repeated standard's name ("standards", sax-check's
// -standards).
func CheckStandards(names []string) error {
	known := checkcatalog.Standards()
	for i, n := range names {
		if !slices.Contains(known, n) {
			return fmt.Errorf("unknown standard %q: give %s", n, strings.Join(known, ", "))
		}
		if slices.Contains(names[:i], n) {
			return fmt.Errorf("%q named twice", n)
		}
	}
	return nil
}
