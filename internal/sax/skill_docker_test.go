//go:build docker

// go test -tags docker -run TestSaxRuntimeHelperDocker ./internal/sax (needs the Claude Code image, make -C images)

package sax

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The authoring skill's sax-runtime.sh, in the harness image as Prepare runs it: it installs a
// checksummed archive's programs onto /tmp/runtimes/bin (a folder in a tarball stripped, its
// bin/ linked), refuses an archive whose SHA-256 doesn't match (exit 7, nothing installed), and
// refuses an architecture it wasn't given an archive for.
func TestSaxRuntimeHelperDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s isn't built (make -C images)", image)
	}
	dir := t.TempDir()
	// tool-1.0/bin/tool, as a runtime's release archive lays it out.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	script := []byte("#!/bin/sh\necho tool 1.0\n")
	for _, h := range []*tar.Header{
		{Name: "tool-1.0/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "tool-1.0/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "tool-1.0/bin/tool", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(script))},
	} {
		tw.WriteHeader(h)
		if h.Typeflag == tar.TypeReg {
			tw.Write(script)
		}
	}
	tw.Close()
	zw.Close()
	tgz := filepath.Join(dir, "tool.tar.gz")
	os.WriteFile(tgz, buf.Bytes(), 0o644)
	b := buf.Bytes()
	h := sha256.Sum256(b)
	sum := hex.EncodeToString(h[:])
	helper, _ := filepath.Abs(filepath.Join("..", "..", "skills", "sax-author", "sax-runtime.sh"))
	hb, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	// The files are copied in, not mounted, so the daemon may be on another machine.
	var setup bytes.Buffer
	sw := tar.NewWriter(&setup)
	for name, body := range map[string][]byte{"setup/sax-runtime.sh": hb, "setup/tool.tar.gz": b} {
		sw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		sw.Write(body)
	}
	sw.Close()
	run := func(script string) (string, error) {
		id, err := exec.Command("docker", "create", "--network", "none", "--entrypoint", "bash", image, "-c", script).Output()
		if err != nil {
			return "", err
		}
		c := strings.TrimSpace(string(id))
		defer exec.Command("docker", "rm", "-f", c).Run()
		cp := exec.Command("docker", "cp", "-", c+":/")
		cp.Stdin = bytes.NewReader(setup.Bytes())
		if out, err := cp.CombinedOutput(); err != nil {
			return string(out), err
		}
		out, err := exec.Command("docker", "start", "-a", c).CombinedOutput()
		return string(out), err
	}
	url := "file:///setup/tool.tar.gz"
	good := "bash /setup/sax-runtime.sh tool amd64 " + url + " " + sum + " arm64 " + url + " " + sum
	out, err := run(good + ` && PATH=/tmp/runtimes/bin:$PATH tool && readlink /tmp/runtimes/bin/tool`)
	if err != nil || !strings.Contains(out, "tool 1.0") || !strings.Contains(out, "/tmp/runtimes/tool/bin/tool") {
		t.Fatalf("install: %v\n%s", err, out)
	}
	bad := strings.Repeat("0", 64)
	out, err = run("bash /setup/sax-runtime.sh tool amd64 " + url + " " + bad + " arm64 " + url + " " + bad + `; echo "exit $?"; ls /tmp/runtimes/bin`)
	if err != nil || !strings.Contains(out, "exit 7") || !strings.Contains(out, "doesn't match the SHA-256") || strings.Contains(out, "\ntool\n") {
		t.Fatalf("a wrong SHA-256: %v\n%s", err, out)
	}
	out, err = run("bash /setup/sax-runtime.sh tool riscv " + url + " " + sum + `; echo "exit $?"`)
	if err != nil || !strings.Contains(out, "no archive given for tool") || !strings.Contains(out, "exit 2") {
		t.Fatalf("no archive for this machine: %v\n%s", err, out)
	}
}
