// Command integration runs the example suite: integration validate, integration manifest,
// integration test -case use/send-receipt -run-dir <dir> (live: it needs POSTCARD_TEST_KEY and a
// real API).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/integration"
)

func main() { os.Exit(sax.Main(integration.Suite())) }
