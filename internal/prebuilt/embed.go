//go:build saxprebuilt

package prebuilt

import (
	"embed"
	"io/fs"
)

// embedded is bin/, written by tools/release binaries before a build with -tags saxprebuilt.
//
//go:embed bin
var embedded embed.FS

func init() {
	sub, err := fs.Sub(embedded, "bin")
	if err != nil {
		panic(err)
	}
	bundle = sub
}
