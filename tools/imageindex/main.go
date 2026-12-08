// Command imageindex checks the multi-platform image indexes the release workflow
// (.github/workflows/release-images.yml) publishes, read from the registry as raw JSON on stdin
// (docker buildx imagetools inspect --raw):
//
//	imageindex platform linux/arm64 <pushed digest>
//	    prints the digest of the platform's image in what was pushed: the pushed digest itself for
//	    an image manifest, or, for an index (an image store that adds attestations), its one entry
//	    for the platform
//	imageindex config linux/arm64
//	    checks an image's configuration (docker buildx imagetools inspect --format '{{json .Image}}'
//	    <repo>@<image digest>) is for the platform: its os, architecture and variant
//	imageindex verify -source <url> [-revision <sha>] [-version <tag>] [-want linux/amd64=sha256:…,linux/arm64=sha256:…]
//	    checks an index is one the workflow made: an index (OCI or Docker's list) whose images are
//	    exactly linux/amd64 and linux/arm64 (attestations aside), annotated with the repository as
//	    its source, a commit (40 hex) as its revision and a release tag (vX.Y.Z) as its version, and,
//	    with -want, holding exactly those digests; -revision and -version require those values
//
// It exits 0 when the check holds, 1 with the reason on stderr otherwise, 2 for a usage error.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

// platforms are the platforms a release publishes, in order.
var platforms = []string{"linux/amd64", "linux/arm64"}

var (
	digestRE   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	versionRE  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
)

const (
	ociIndex    = "application/vnd.oci.image.index.v1+json"
	dockerList  = "application/vnd.docker.distribution.manifest.list.v2+json"
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
	dockerImage = "application/vnd.docker.distribution.manifest.v2+json"
	// The OCI annotations the workflow sets on an index it publishes.
	annSource   = "org.opencontainers.image.source"
	annRevision = "org.opencontainers.image.revision"
	annVersion  = "org.opencontainers.image.version"
)

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	} `json:"platform"`
	Annotations map[string]string `json:"annotations"`
}

type document struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	Manifests     []descriptor      `json:"manifests"`
	Config        *descriptor       `json:"config"`
	Annotations   map[string]string `json:"annotations"`
}

func main() {
	out, err := run(os.Args[1:], os.Stdin)
	var usage usageError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintln(os.Stderr, "imageindex:", err)
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "imageindex:", err)
		os.Exit(1)
	}
	if out != "" {
		fmt.Println(out)
	}
}

type usageError struct{ msg string }

func (u usageError) Error() string { return u.msg }

func run(args []string, stdin io.Reader) (string, error) {
	if len(args) == 0 {
		return "", usageError{"usage: imageindex platform <os/arch> <pushed digest> | config <os/arch> | verify -source <url> [-revision <sha>] [-version <tag>] [-want <platform>=<digest>,...]"}
	}
	// stdin is read only once the command and its arguments are good.
	read := func() (document, error) {
		var doc document
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return doc, err
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return doc, fmt.Errorf("not an image manifest or index: %v", err)
		}
		return doc, nil
	}
	switch args[0] {
	case "platform":
		if len(args) != 3 || !slices.Contains(platforms, args[1]) || !digestRE.MatchString(args[2]) {
			return "", usageError{"usage: imageindex platform linux/amd64|linux/arm64 sha256:<64 hex>"}
		}
		doc, err := read()
		if err != nil {
			return "", err
		}
		return platformDigest(doc, args[1], args[2])
	case "config":
		if len(args) != 2 || !slices.Contains(platforms, args[1]) {
			return "", usageError{"usage: imageindex config linux/amd64|linux/arm64"}
		}
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return "", err
		}
		return "", checkConfig(raw, args[1])
	case "verify":
		fs := flag.NewFlagSet("verify", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		source := fs.String("source", "", "the repository's URL the index must name")
		revision := fs.String("revision", "", "the commit the index must name")
		version := fs.String("version", "", "the release tag the index must name")
		want := fs.String("want", "", "platform=digest pairs the index must hold, comma-separated")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 || *source == "" {
			return "", usageError{"usage: imageindex verify -source <url> [-revision <sha>] [-version <tag>] [-want <platform>=<digest>,...]"}
		}
		wants := map[string]string{}
		if *want != "" {
			for _, kv := range strings.Split(*want, ",") {
				p, d, ok := strings.Cut(kv, "=")
				if !ok || !slices.Contains(platforms, p) || !digestRE.MatchString(d) {
					return "", usageError{fmt.Sprintf("-want %q: give platform=sha256:<64 hex>", kv)}
				}
				wants[p] = d
			}
			if len(wants) != len(platforms) {
				return "", usageError{"-want names every platform"}
			}
		}
		doc, err := read()
		if err != nil {
			return "", err
		}
		return "", verify(doc, *source, *revision, *version, wants)
	}
	return "", usageError{fmt.Sprintf("unknown command %q", args[0])}
}

// isIndex reports whether doc is a multi-platform index.
func isIndex(doc document) bool {
	return (doc.MediaType == ociIndex || doc.MediaType == dockerList || doc.MediaType == "" && doc.Config == nil && doc.Manifests != nil) &&
		doc.SchemaVersion == 2
}

// attestation reports whether d is an attestation's entry (an image store adds one per image),
// not an image.
func attestation(d descriptor) bool {
	return d.Platform != nil && d.Platform.OS == "unknown" && d.Platform.Architecture == "unknown" &&
		d.Annotations["vnd.docker.reference.type"] == "attestation-manifest"
}

// images is an index's images by platform; an entry that isn't one of platforms (or an
// attestation), or a platform twice, is an error.
func images(doc document) (map[string]string, error) {
	out := map[string]string{}
	for _, d := range doc.Manifests {
		if attestation(d) {
			continue
		}
		if d.Platform == nil {
			return nil, fmt.Errorf("an entry with no platform: %s", d.Digest)
		}
		p := d.Platform.OS + "/" + d.Platform.Architecture
		if err := published(p, d.Platform.Variant); err != nil {
			return nil, err
		}
		if d.MediaType != ociManifest && d.MediaType != dockerImage {
			return nil, fmt.Errorf("the %s entry is a %q, not an image manifest", p, d.MediaType)
		}
		if !digestRE.MatchString(d.Digest) {
			return nil, fmt.Errorf("the %s entry's digest %q", p, d.Digest)
		}
		if _, dup := out[p]; dup {
			return nil, fmt.Errorf("two images for %s", p)
		}
		out[p] = d.Digest
	}
	return out, nil
}

// published checks the platform p (os/arch) with variant v is one a release publishes: arm64's
// only variant is v8, amd64 has none.
func published(p, v string) error {
	if !slices.Contains(platforms, p) || v != "" && !(p == "linux/arm64" && v == "v8") {
		return fmt.Errorf("an image for %s%s, not one a release publishes", p, map[bool]string{true: "/" + v}[v != ""])
	}
	return nil
}

// checkConfig checks raw, an image's configuration, is for platform: an object with its os,
// architecture and variant (none, or v8 for arm64), as the build for that platform makes it.
func checkConfig(raw []byte, platform string) error {
	var c *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c == nil {
		return fmt.Errorf("not an image's configuration: %v", err)
	}
	if c.OS == "" || c.Architecture == "" {
		return fmt.Errorf("the image's configuration names no os or architecture (os %q, architecture %q)", c.OS, c.Architecture)
	}
	p := c.OS + "/" + c.Architecture
	if err := published(p, c.Variant); err != nil {
		return err
	}
	if p != platform {
		return fmt.Errorf("the image is built for %s, not %s", p, platform)
	}
	return nil
}

// platformDigest is the digest of platform's image in what was pushed as pushed.
func platformDigest(doc document, platform, pushed string) (string, error) {
	if doc.MediaType == ociManifest || doc.MediaType == dockerImage {
		return pushed, nil // a single image: what was pushed is the platform's image
	}
	if !isIndex(doc) {
		return "", fmt.Errorf("neither an image manifest nor an index (mediaType %q)", doc.MediaType)
	}
	imgs, err := images(doc)
	if err != nil {
		return "", err
	}
	d, ok := imgs[platform]
	if !ok || len(imgs) != 1 {
		return "", fmt.Errorf("the pushed index holds %d images, want one for %s", len(imgs), platform)
	}
	return d, nil
}

// verify checks doc is an index the release workflow made.
func verify(doc document, source, revision, version string, want map[string]string) error {
	if !isIndex(doc) {
		return fmt.Errorf("not a multi-platform index (mediaType %q)", doc.MediaType)
	}
	imgs, err := images(doc)
	if err != nil {
		return err
	}
	if len(imgs) != len(platforms) {
		return fmt.Errorf("the index holds images for %d platforms, want %s", len(imgs), strings.Join(platforms, " and "))
	}
	for p, d := range want {
		if imgs[p] != d {
			return fmt.Errorf("the index's %s image is %s, want %s", p, imgs[p], d)
		}
	}
	a := doc.Annotations
	switch {
	case a[annSource] != source:
		return fmt.Errorf("the index's %s is %q, want %q: it wasn't published by this repository's release", annSource, a[annSource], source)
	case !revisionRE.MatchString(a[annRevision]) || revision != "" && a[annRevision] != revision:
		return fmt.Errorf("the index's %s is %q", annRevision, a[annRevision])
	case !versionRE.MatchString(a[annVersion]) || version != "" && a[annVersion] != version:
		return fmt.Errorf("the index's %s is %q", annVersion, a[annVersion])
	}
	return nil
}
