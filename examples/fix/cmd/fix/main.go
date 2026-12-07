// Command fix runs the example suite: fix validate, fix manifest, and fix fix -case
// use/create-invoice -run-dir <dir> -shim shims/clearer-error.json -n 20 (live: it needs
// TALLY_TEST_KEY and a real API).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/fix"
)

func main() { os.Exit(sax.Main(fix.Suite())) }
