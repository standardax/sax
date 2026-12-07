//go:build docker

// go test -tags docker -run TestMailpitDocker ./internal/runner (needs the agent image and the
// proxy base image, make -C images, and pulls the pinned Mailpit image)

package runner

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/inbox"
)

// A real Mailpit sidecar: a command in the agent's container sends mail over SMTP to the
// provider's host, the record has it, the agent can't reach Mailpit's API, and nothing is left.
func TestMailpitDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	spec := testSpec(t, "x/mailpit")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/mailref"
	spec.Inboxes = []string{"customer"}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "sent" {
		t.Fatalf("turns %+v (\"api reachable\": the agent reached Mailpit's API)", r.Turns)
	}
	if len(r.Emails) != 1 {
		t.Fatalf("emails %+v", r.Emails)
	}
	e := r.Emails[0]
	addr := r.Inboxes["customer"]
	if !strings.HasSuffix(addr, "@"+inbox.DefaultDomain) || e.Subject != "Welcome from the sandbox" || e.Source != "inbox:customer" ||
		len(e.To) != 1 || e.To[0] != addr || len(e.Links) != 1 || len(e.Attachments) != 1 || e.Attachments[0].Name != "note.txt" {
		t.Fatalf("email %+v", e)
	}
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "name=dev-", "--format", "{{.Names}}").Output()
	for _, n := range strings.Fields(string(out)) {
		if strings.Contains(n, "-sc-mailpit") {
			t.Errorf("left behind: %s", n)
		}
	}
	nets, _ := exec.Command("docker", "network", "ls", "--format", "{{.Name}}").Output()
	if strings.Count(string(nets), "dev-") > 0 {
		t.Logf("networks named dev-: %s (other runs may be in flight)", nets)
	}
}
