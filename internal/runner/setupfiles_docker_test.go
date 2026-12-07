//go:build docker

// go test -tags docker -run TestSetupFilesDocker ./internal/runner (needs the agent image and the
// proxy base image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// World.SetupFiles in a real container: Prepare reads /setup, and the agent's first turn can't see
// it.
func TestSetupFilesDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/setup")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/setupref"
	spec.SetupFiles = "testdata/setupfiles"
	spec.Prepare = [][]string{{"sh", "-c", "cat /setup/seed.txt > /work/seeded.txt"}}
	hooks := Hooks{
		Drive: startOnly,
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "no setup files" {
		t.Fatalf("turns %+v (\"setup files visible\": the agent could read World.SetupFiles)", r.Turns)
	}
	if b, err := os.ReadFile(filepath.Join(spec.RunDir, "start", "seeded.txt")); err != nil || string(b) != "seeded from /setup\n" {
		t.Errorf("Prepare didn't read /setup: %q %v", b, err)
	}
}
