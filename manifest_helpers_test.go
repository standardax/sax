package sax

import (
	"io"

	"github.com/standardax/sax/internal/manifest"
)

// ManifestOptions and Manifest are saxtest's (a test of package sax can't import saxtest): the
// manifest of the cases (all when nil), as saxtest.Manifest and the manifest command print it.
type ManifestOptions = manifest.Options

func Manifest(w io.Writer, s *Suite, cases []Case, o ManifestOptions) error {
	return manifest.Render(w, buildManifest(s, cases, o), o)
}
