// Command stamped prints its version line, as sax-check -version does, for the release tool's
// test that buildFlags' -ldflags reach the names they set.
package main

import (
	"fmt"

	"github.com/standardax/sax/internal/saxrev"
)

func main() { fmt.Println(saxrev.Version().Line("sax-check")) }
