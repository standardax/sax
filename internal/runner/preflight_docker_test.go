//go:build docker

// go test -tags docker -run TestRegistryPreflightDocker ./internal/runner (needs the agent image,
// the proxy base image and the internet: it reaches npm's and PyPI's registries)

package runner

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// In the real image, through the real proxy, the pre-flight finds npm and pip and both registries
// answer; their requests are the pre-flight's ("prepare"), not the first turn's.
func TestRegistryPreflightDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/preflight")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/toolref"
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly,
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) }})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Preflight) != 2 || r.Preflight[0].Registry != "npm" || !r.Preflight[0].OK || r.Preflight[1].Registry != "pypi" || !r.Preflight[1].OK {
		t.Fatalf("preflight %+v", r.Preflight)
	}
	n := 0
	for _, q := range r.Requests {
		if q.URL == Registries["npm"].URL || q.URL == Registries["pypi"].URL {
			n++
			if q.Turn != prepareTurn {
				t.Errorf("the pre-flight's request %s is the turn %q's", q.URL, q.Turn)
			}
		}
	}
	if n < 2 {
		t.Errorf("the pre-flight's requests aren't in the record: %d", n)
	}
}
