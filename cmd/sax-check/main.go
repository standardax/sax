// Command sax-check is sax's old name, kept for one release: it runs sax (cmd/sax), saying its new
// name in a note on stderr.
package main

import "github.com/standardax/sax/cmd/internal/saxcmd"

func main() { saxcmd.Main("sax-check") }
