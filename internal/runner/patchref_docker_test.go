//go:build docker

// go test -tags docker -run TestPatchReferenceDocker ./internal/runner (needs the agent image and the proxy base
// image, make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// A build case's patch reference on a real sandbox: app.patch is applied to the starter repo's fresh copy, Prepare
// runs again after it (the patch changes package.json), the edits are the patch's files, and the exercise starts the patched app.
func TestPatchReferenceDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/patch")
	spec.Image, spec.Reference, spec.ReferenceDir, spec.Repo = image, true, "testdata/patchref", "testdata/patchrepo"
	spec.Prepare = [][]string{{"sh", "-c", "echo prepared >> /work/prepared.log"}}
	spec.Exercise = &ExerciseSpec{Start: []string{"node", "app.js"}, ReadyURL: "http://127.0.0.1:3000/health", ReadyWithin: 30 * time.Second,
		Requests:     []ExerciseRequest{{ID: "go", Method: "GET", URL: "http://127.0.0.1:3000/go", Within: 20 * time.Second}},
		SettleWithin: 2 * time.Second, SettleIdle: time.Second}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	e := r.Exercise
	if r.Incomplete != "" || e == nil || !e.Ran || e.Void != "" || e.Failed != "" || len(e.Answers) != 1 {
		t.Fatalf("incomplete %q, exercise %+v", r.Incomplete, e)
	}
	if got := string(e.Answers[0].RespBody); got != "after" {
		t.Fatalf("the exercise's answer is %q: the patch wasn't applied", got)
	}
	var lines []string
	for _, c := range r.Commands {
		lines = append(lines, c.Line)
	}
	if !slices.Contains(lines, "git apply --whitespace=nowarn -- /reference/app.patch") || !slices.Contains(lines, "sh -c echo prepared >> /work/prepared.log") {
		t.Errorf("commands %q: want the apply and prepare again", lines)
	}
	want := []rec.Edit{{Path: "added.txt", Op: "create"}, {Path: "app.js", Op: "modify"}, {Path: "package.json", Op: "modify"}}
	var got []rec.Edit
	for _, ed := range r.Edits {
		got = append(got, rec.Edit{Path: ed.Path, Op: ed.Op})
	}
	if !slices.Equal(got, want) {
		t.Errorf("edits %v, want %v", got, want)
	}
}
