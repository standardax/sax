package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A sidecar may get back only the capabilities an entrypoint needs to drop to its own user.
func TestSidecarCapAdd(t *testing.T) {
	if err := CheckSidecars([]Sidecar{{Name: "db", Image: "postgres:17", CapAdd: SidecarCaps}}); err != nil {
		t.Fatal(err)
	}
	for _, cp := range []string{"SYS_ADMIN", "NET_ADMIN", "NET_RAW", "chown"} {
		err := CheckSidecars([]Sidecar{{Name: "db", Image: "postgres:17", CapAdd: []string{cp}}})
		if err == nil || !strings.Contains(err.Error(), "isn't one a sidecar may get") {
			t.Errorf("%s: %v", cp, err)
		}
	}
}

// KILL goes only to a sidecar run as root that drops to its own user (a local MCP server's
// mcp-host, which must signal its server's processes): never a service, the browser or the person.
func TestSidecarKillOnlyAsRoot(t *testing.T) {
	if err := CheckSidecars([]Sidecar{{Name: "mcp-notes", Image: "img:1", User: "0", CapAdd: append(slices.Clone(SidecarCaps), SidecarKill)}}); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"", "1000", "0:0"} {
		err := CheckSidecars([]Sidecar{{Name: "db", Image: "postgres:17", User: user, CapAdd: []string{SidecarKill}}})
		if err == nil || !strings.Contains(err.Error(), "only for a sidecar run as root") {
			t.Errorf("user %q: %v", user, err)
		}
	}
	if slices.Contains(SidecarCaps, SidecarKill) {
		t.Error("SidecarCaps, which services get, holds KILL")
	}
}

// A sidecar's log is kept up to SidecarLogCap, with a line saying it was cut.
func TestSidecarLogsCapped(t *testing.T) {
	defer func(c int) { SidecarLogCap = c }(SidecarLogCap)
	SidecarLogCap = 1000
	scriptDocker(t, `head -c 100000 /dev/zero | tr '\0' x`)
	d := &dockerSidecars{containers: map[string]string{"db": "c-db"}}
	b, err := d.Logs(context.Background(), "db")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 1100 || !strings.Contains(string(b), "the log was cut at 1000 bytes") || !strings.HasPrefix(string(b), "xxxx") {
		t.Errorf("%d bytes: %.80q", len(b), b)
	}
	scriptDocker(t, `echo short`)
	if b, err := d.Logs(context.Background(), "db"); err != nil || string(b) != "short\n" {
		t.Errorf("%q %v", b, err)
	}
}
