//go:build docker

// go test -tags docker -run TestAppStateDocker ./internal/runner (needs the agent image and the proxy base image,
// make -C images)

package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The exercise reads each app_state file before the app starts and after the window closes: absent before (404),
// the app's write after (200, the YAML as JSON, with the run's token), and a link on the path never followed (422: the fact fails).
func TestAppStateDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/appstate")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/appstateref"
	spec.Exercise = &ExerciseSpec{Start: []string{"node", "app.js"}, ReadyURL: "http://127.0.0.1:3000/health", ReadyWithin: 30 * time.Second,
		Requests:     []ExerciseRequest{{ID: "go", Method: "GET", URL: "http://127.0.0.1:3000/go?t={{run.token}}", Within: 20 * time.Second}},
		SettleWithin: 2 * time.Second, SettleIdle: time.Second, AppState: []string{"data/state.yaml", "data/linked.json"}}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if e := r.Exercise; r.Incomplete != "" || e == nil || !e.Ran || e.Void != "" {
		t.Fatalf("incomplete %q, exercise %+v", r.Incomplete, e)
	}
	reads := r.Verify["app_state:data/state.yaml"]
	if len(reads) != 2 || reads[0].Phase != PhaseBefore || reads[0].Status != 404 || reads[1].Phase != PhaseAfter || reads[1].Status != 200 {
		t.Fatalf("state.yaml reads %+v", reads)
	}
	if body := string(reads[1].RespBody); !strings.Contains(body, r.RunToken) || !strings.Contains(body, `"decision":"ACCEPT"`) {
		t.Errorf("the read after: %s", body)
	}
	e := r.Exercise
	if reads[0].At < e.Isolated || reads[0].At > e.Start || reads[1].At < e.End || reads[1].At > e.Stopping {
		t.Errorf("reads at %v and %v, outside [%v, %v] and [%v, %v]", reads[0].At, reads[1].At, e.Isolated, e.Start, e.End, e.Stopping)
	}
	linked := r.Verify["app_state:data/linked.json"]
	if len(linked) != 2 || linked[1].Status != 422 || !strings.Contains(linked[1].Error, "symbolic link") {
		t.Errorf("linked.json reads %+v", linked)
	}
}
