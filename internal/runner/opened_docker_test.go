//go:build docker

// go test -tags docker -run TestOpenedScriptDocker ./internal/runner (needs the agent image, make -C images)

package runner

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// openedScript reads sax-open's URL file in the agent's image as asked (from an offset, at most a
// count), and its one open of the file holds when the agent swaps it after the regular-file test:
// a symlink is refused, a FIFO (with no writer, or one that never writes) returns at once, and a
// device ends at the count.
func TestOpenedScriptDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s isn't built (make -C images)", image)
	}
	// The read alone, as it runs once a swap made the test before it pass.
	_, read, _ := strings.Cut(openedScript, "\n")
	setup := `set -e; printf 0123456789 > /tmp/u; ln -s /tmp/u /tmp/l; mkfifo /tmp/f /tmp/w; (sleep 30 > /tmp/w &) ; sleep 0.2`
	for _, tc := range []struct {
		name, script, file, skip, count string
		want                            string
		wantErr                         bool
	}{
		{"a slice", openedScript, "/tmp/u", "3", "4", "3456", false},
		{"to the end", openedScript, "/tmp/u", "7", "99", "789", false},
		{"past the end", openedScript, "/tmp/u", "20", "4", "", false},
		{"a symlink, tested", openedScript, "/tmp/l", "0", "4", "", false},
		{"a FIFO, tested", openedScript, "/tmp/f", "0", "4", "", false},
		{"a symlink, swapped in", read, "/tmp/l", "0", "4", "", true},
		{"a FIFO, swapped in", read, "/tmp/f", "0", "4", "", false},
		{"a silent writer's FIFO, swapped in", read, "/tmp/w", "0", "4", "", true},
		{"a device, swapped in", read, "/dev/zero", "0", "5", "\x00\x00\x00\x00\x00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			cmd := exec.Command("docker", "run", "--rm", "--network", "none", "--user", "agent", "--entrypoint", "/bin/sh", image,
				"-c", setup+"; exec /bin/sh -c \"$0\" sh \"$@\"", tc.script, tc.file, tc.skip, tc.count)
			var out, errb strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errb
			err := cmd.Run()
			if took := time.Since(start); took > 20*time.Second {
				t.Fatalf("took %s: the read blocked", took)
			}
			if out.String() != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("out %q err %v (stderr %q), want %q err %v", out.String(), err, errb.String(), tc.want, tc.wantErr)
			}
		})
	}
}
