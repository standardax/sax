//go:build docker

package brief

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestDockerCLIWalk: an image's CLI is read in containers with no network, as nobody, and the skip
// list is never run.
func TestDockerCLIWalk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const img = "sax-brief-test-cli:1"
	df := `FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
RUN printf '#!/bin/sh\ncase "$1" in\n --help) printf "Commands:\\n  net  show the network\\n  update  never run\\n  hang  waits\\n"; exit 0;;\n net) echo "net=$(ls /sys/class/net | tr "\\n" " ")uid=$(id -u)"; exit 0;;\n update) touch /tmp/updated; echo UPDATED; exit 0;;\n hang) sleep 600;;\nesac\n' > /usr/local/bin/acme && chmod 755 /usr/local/bin/acme
`
	build := exec.CommandContext(ctx, "docker", "build", "-q", "-t", img, "-")
	build.Stdin = strings.NewReader(df)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	d, err := NewDockerCLI(ctx, "image:"+img, "acme")
	if err != nil {
		t.Fatal(err)
	}
	cli := WalkCLI(ctx, d, "image:"+img, "acme")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	// Nothing left: not the hanging command's container either.
	if out, _ := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "label="+cliLabel+"="+d.id).Output(); strings.TrimSpace(string(out)) != "" {
		t.Errorf("containers left: %s", out)
	}
	var net string
	for _, c := range cli.Commands {
		if len(c.Path) == 1 && c.Path[0] == "net" {
			net = c.Help
		}
		if strings.Contains(c.Help, "UPDATED") {
			t.Error("update ran")
		}
	}
	if !strings.Contains(net, "net=lo uid=65534") {
		t.Errorf("net: %q (want only lo, as nobody)", net)
	}
	if strings.Join(cli.Skipped, ",") != "update" {
		t.Errorf("skipped: %v", cli.Skipped)
	}
	if !strings.Contains(strings.Join(cli.Notes, " "), "hang") {
		t.Errorf("a hanging command wasn't stopped: %v", cli.Notes)
	}
}
