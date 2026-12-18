// Command notes runs sax's example suite (examples/notes) with the Modal backend registered, so
// -sandbox modal runs it in Modal. From backends/modal:
//
//	go run ./cmd/notes test -suite-dir ../../examples/notes -case use/create-note -sandbox modal -harness codex -run-dir runs/modal-first
package main

import (
	"os"

	"github.com/standardax/sax"
	_ "github.com/standardax/sax/backends/modal"
	"github.com/standardax/sax/examples/notes"
)

func main() { os.Exit(sax.Main(notes.Suite())) }
