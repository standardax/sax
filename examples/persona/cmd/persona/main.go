// Command persona runs the persona example: persona validate, persona manifest, persona test -case
// use/slugify-follow-ups -run-dir <dir> (live: it needs the harness's key and the judge's, whose
// model writes the simulated user's messages).
package main

import (
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/examples/persona"
)

func main() { os.Exit(sax.Main(persona.Suite())) }
