// Command pick runs the example suite: pick validate, pick manifest, pick test pick -run-dir <dir>
// (live: it calls the agents' models and the classifier, up to the study's MaxUSD).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/pick"
)

func main() { os.Exit(sax.Main(pick.Suite())) }
