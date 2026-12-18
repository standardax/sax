// Command config runs the config suite in vendor.json from its folder: config validate, config
// manifest, config test -case use/postcard -run-dir <dir> (live: it needs ACME_POST_TEST_KEY and a
// real API). It loads the config as a suite's own command does, where hooks would be given;
// sax-check suite -mode cases -config vendor.json -- <command> does the same without Go.
package main

import (
	"fmt"
	"os"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxconfig"
)

func main() {
	s, err := saxconfig.Load("vendor.json", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(sax.Main(s))
}
