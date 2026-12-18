//go:build docker

// go test -tags docker -run TestExerciseDocker ./internal/runner (needs the agent image and the
// proxy base image, make -C images)

package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// The exercise on a real sandbox: the agent's leftover process is stopped before the app starts;
// the app runs in the agent's folder with only its own environment (World.Env, the proxy's
// settings, none of the image's other variables); its request while sax's request ran is stamped
// with that request's phase and carries the run's token; what its SIGTERM handler sends is stamped
// shutdown, never settle or a request's; nothing of it is the session's; the verify reads lie
// between isolation and the app's start, and between the window's close and the app's stop.
func TestExerciseDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/exercise")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/exerciseref"
	spec.RenderEnv = func(TemplateContext) (map[string]string, error) {
		return map[string]string{"APP_WORLD_FLAG": "yes"}, nil
	}
	spec.Exercise = &ExerciseSpec{Start: []string{"node", "app.js"}, ReadyURL: "http://127.0.0.1:3000/health", ReadyWithin: 30 * time.Second,
		Requests:     []ExerciseRequest{{ID: "go", Method: "GET", URL: "http://127.0.0.1:3000/go?t={{run.token}}", Within: 20 * time.Second}},
		SettleWithin: 5 * time.Second, SettleIdle: time.Second}
	verify := func(h SetupHandle, phase string) error {
		h.(setupHandle).Observe("state", rec.Request{Event: rec.Event{Phase: phase}, Method: "GET", URL: "https://api.vendor.example/v1/state", Status: 200})
		return nil
	}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Verify: verify})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	e := r.Exercise
	if r.Incomplete != "" || e == nil || !e.Ran || e.Void != "" || e.Failed != "" || len(e.Answers) != 1 {
		t.Fatalf("incomplete %q, exercise %+v", r.Incomplete, e)
	}
	var got struct {
		Env      []string `json:"env"`
		Cwd      string   `json:"cwd"`
		Leftover bool     `json:"leftover"`
	}
	if err := json.Unmarshal(e.Answers[0].RespBody, &got); err != nil {
		t.Fatalf("answer %s: %v", e.Answers[0].RespBody, err)
	}
	if got.Leftover {
		t.Error("the agent's leftover process was running beside the app")
	}
	if got.Cwd != "/work" {
		t.Errorf("the app ran in %s", got.Cwd)
	}
	for _, k := range []string{"APP_WORLD_FLAG", "HTTPS_PROXY", "PATH", "HOME"} {
		if !slices.Contains(got.Env, k) {
			t.Errorf("the app's environment lacks %s: %q", k, got.Env)
		}
	}
	for _, k := range []string{"NODE_OPTIONS", "DISABLE_AUTOUPDATER", "YARN_VERSION"} {
		if slices.Contains(got.Env, k) {
			t.Errorf("the app's environment has the image's %s: %q", k, got.Env)
		}
	}
	var goReq, bye bool
	for _, q := range e.Requests {
		switch {
		case strings.Contains(q.URL, "/v1/go"):
			goReq = q.Phase == "request:go" && strings.Contains(q.URL, r.RunToken)
		case strings.Contains(q.URL, "/v1/bye"):
			bye = q.Phase == rec.PhaseShutdown
		}
	}
	if !goReq || !bye {
		t.Errorf("the app's requests %+v (token %s)", e.Requests, r.RunToken)
	}
	for _, q := range r.Requests {
		if strings.Contains(q.URL, "vendor.invalid") {
			t.Errorf("the app's request is the session's: %+v", q)
		}
	}
	if reads := r.Verify["state"]; len(reads) != 2 || reads[0].At < e.Isolated || reads[0].At > e.Start || reads[1].At < e.End || reads[1].At > e.Stopping {
		t.Errorf("verify reads %+v around isolated %v start %v end %v stopping %v", reads, e.Isolated, e.Start, e.End, e.Stopping)
	}
	if e.Stopping < e.End || e.End < e.ReadyAt || e.ReadyAt < e.Start || e.Start < e.Isolated {
		t.Errorf("timeline isolated %v start %v ready %v end %v stopping %v", e.Isolated, e.Start, e.ReadyAt, e.End, e.Stopping)
	}
}
