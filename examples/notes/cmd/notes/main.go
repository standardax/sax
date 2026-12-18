// Command notes runs the example suite: notes validate, notes manifest, notes test -case
// use/create-note -run-dir <dir> (live: it needs ACME_NOTES_KEY and a real API).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/notes"
)

func main() { os.Exit(sax.Main(notes.Suite())) }
