// Command quote runs the example suite: quote validate, quote manifest, quote test -case
// use/order-booklets -run-dir <dir> (live: it needs INKWELL_TEST_KEY and a real API).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/quote"
)

func main() { os.Exit(sax.Main(quote.Suite())) }
