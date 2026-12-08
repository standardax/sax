package main

import (
	"errors"
	"strings"
	"testing"
)

const (
	dAMD = "sha256:" + "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	dARM = "sha256:" + "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	dATT = "sha256:" + "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	rev  = "0123456789abcdef0123456789abcdef01234567"
	src  = "https://github.com/example/sax"
)

func entry(digest, os, arch, variant string) string {
	v := ""
	if variant != "" {
		v = `,"variant":"` + variant + `"`
	}
	return `{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + digest + `","size":1,"platform":{"os":"` + os + `","architecture":"` + arch + `"` + v + `}}`
}

const attEntry = `{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + dATT + `","size":1,"platform":{"os":"unknown","architecture":"unknown"},"annotations":{"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":"` + dAMD + `"}}`

func index(mediaType string, ann string, entries ...string) string {
	a := ""
	if ann != "" {
		a = `,"annotations":{` + ann + `}`
	}
	return `{"schemaVersion":2,"mediaType":"` + mediaType + `","manifests":[` + strings.Join(entries, ",") + `]` + a + `}`
}

func annotations(source, revision, version string) string {
	return `"org.opencontainers.image.source":"` + source + `","org.opencontainers.image.revision":"` + revision + `","org.opencontainers.image.version":"` + version + `"`
}

func TestVerify(t *testing.T) {
	good := annotations(src, rev, "v1.2.3")
	want := "-want=linux/amd64=" + dAMD + ",linux/arm64=" + dARM
	args := []string{"verify", "-source", src}
	for _, c := range []struct {
		name string
		doc  string
		args []string
		ok   bool
	}{
		{"an OCI index, arm64/v8 and an attestation", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "v8"), attEntry), args, true},
		{"Docker's manifest list", index(dockerList, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, true},
		{"the digests wanted", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), append(args, want, "-revision", rev, "-version", "v1.2.3"), true},
		{"another digest", index(ociIndex, good, entry(dATT, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), append(args, want), false},
		{"another revision", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), append(args, "-revision", strings.Repeat("f", 40)), false},
		{"no annotations", index(ociIndex, "", entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, false},
		{"another source", index(ociIndex, annotations("https://example.com/other", rev, "v1.2.3"), entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, false},
		{"a bad version", index(ociIndex, annotations(src, rev, "latest"), entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, false},
		{"one platform", index(ociIndex, good, entry(dAMD, "linux", "amd64", "")), args, false},
		{"a platform twice", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, false},
		{"a third platform", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", ""), entry(dATT, "linux", "s390x", "")), args, false},
		{"an untyped unknown entry", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", ""), entry(dATT, "unknown", "unknown", "")), args, false},
		{"arm/v7", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "v7")), args, false},
		{"another version", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), append(args, "-version", "v1.2.4"), false},
		{"a revision that isn't a commit", index(ociIndex, annotations(src, "abc", "v1.2.3"), entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", "")), args, false},
		{"a nested index", index(ociIndex, good, entry(dAMD, "linux", "amd64", ""), strings.Replace(entry(dARM, "linux", "arm64", ""), ociManifest, ociIndex, 1)), args, false},
		{"a single image", `{"schemaVersion":2,"mediaType":"` + ociManifest + `","config":{"mediaType":"x","digest":"` + dAMD + `"}}`, args, false},
	} {
		_, err := run(c.args, strings.NewReader(c.doc))
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestPlatform(t *testing.T) {
	// A single image pushed is the platform's image.
	img := `{"schemaVersion":2,"mediaType":"` + dockerImage + `","config":{"mediaType":"x","digest":"` + dATT + `"}}`
	if got, err := run([]string{"platform", "linux/amd64", dAMD}, strings.NewReader(img)); err != nil || got != dAMD {
		t.Errorf("a manifest: %q %v", got, err)
	}
	// An index pushed (an image and its attestation): its image's digest.
	idx := index(ociIndex, "", entry(dARM, "linux", "arm64", ""), attEntry)
	if got, err := run([]string{"platform", "linux/arm64", dAMD}, strings.NewReader(idx)); err != nil || got != dARM {
		t.Errorf("an index: %q %v", got, err)
	}
	// An index for another platform, or for two, isn't what one platform's push makes.
	for _, doc := range []string{index(ociIndex, "", entry(dAMD, "linux", "amd64", "")), index(ociIndex, "", entry(dAMD, "linux", "amd64", ""), entry(dARM, "linux", "arm64", ""))} {
		if _, err := run([]string{"platform", "linux/arm64", dAMD}, strings.NewReader(doc)); err == nil {
			t.Errorf("accepted %s", doc)
		}
	}
	var u usageError
	for _, args := range [][]string{{"platform", "linux/arm64", "sha256:short"}, {"platform", "windows/amd64", dAMD}, {"verify"}, {"verify", "-source", src, "-want", "linux/amd64=" + dAMD}, {"verify", "-source", src, "-want", "linux/amd64"}, {"nope"}, {}} {
		if _, err := run(args, strings.NewReader("{}")); !errors.As(err, &u) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
}

// config checks an image's configuration (imagetools inspect --format '{{json .Image}}', read by
// the image's digest) is for the platform it's published under: a mislabeled build can't be
// assembled into the index under the wrong platform.
func TestConfig(t *testing.T) {
	cfg := func(os, arch, variant string) string {
		v := ""
		if variant != "" {
			v = `,"variant":"` + variant + `"`
		}
		return `{"created":"2026-12-01T00:00:00Z","os":"` + os + `","architecture":"` + arch + `"` + v + `,"config":{"Cmd":["/bin/sh"]}}`
	}
	for _, c := range []struct {
		platform, doc string
		ok            bool
	}{
		{"linux/amd64", cfg("linux", "amd64", ""), true},
		{"linux/arm64", cfg("linux", "arm64", ""), true},
		{"linux/arm64", cfg("linux", "arm64", "v8"), true},
		{"linux/arm64", cfg("linux", "amd64", ""), false},
		{"linux/amd64", cfg("linux", "arm64", ""), false},
		{"linux/amd64", cfg("linux", "amd64", "v8"), false},
		{"linux/arm64", cfg("linux", "arm64", "v7"), false},
		{"linux/amd64", cfg("windows", "amd64", ""), false},
		{"linux/amd64", cfg("", "amd64", ""), false},
		{"linux/amd64", cfg("linux", "", ""), false},
		{"linux/amd64", `{}`, false},
		{"linux/amd64", `null`, false},
		{"linux/amd64", `{"linux/amd64":` + cfg("linux", "amd64", "") + `}`, false}, // an index's map, not one image
		{"linux/amd64", `not json`, false},
	} {
		_, err := run([]string{"config", c.platform}, strings.NewReader(c.doc))
		var u usageError
		if (err == nil) != c.ok || errors.As(err, &u) {
			t.Errorf("%s %s: %v", c.platform, c.doc, err)
		}
	}
	var u usageError
	for _, args := range [][]string{{"config"}, {"config", "windows/amd64"}, {"config", "linux/amd64", "extra"}} {
		if _, err := run(args, strings.NewReader("{}")); !errors.As(err, &u) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
}
