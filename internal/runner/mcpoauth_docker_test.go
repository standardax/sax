//go:build docker

// go test -tags docker -run TestMCPOAuthDocker ./internal/runner (needs the agent image, the proxy
// base image and the fake OAuth server's, make -C images)

package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// In the real sandbox: an MCP OAuth token stored by mcp-auth (here a file, its access token
// expired) for the fake OAuth server's MCP endpoint, a service of the run. The agent's MCP client
// holds only the placeholder; the proxy, in its own container, refreshes the token at the pinned
// token URL and swaps it in on the server's URL; the server's echo of the real token reaches the
// agent as the placeholder; the rotated refresh token is stored back in the file; and the run
// folder holds no real value, old or new.
func TestMCPOAuthDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:2", FakeOAuthImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	rnd := func(prefix string) string {
		b := make([]byte, 16)
		rand.Read(b)
		return prefix + hex.EncodeToString(b)
	}
	access, refresh := rnd("fo_at_"), rnd("fo_rt_")
	first := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "http://oauth:8080/mcp", Indicator: "http://oauth:8080/mcp", Issuer: "http://oauth:8080",
		TokenURL: "http://oauth:8080/token", ClientID: "sax-docker-client", AuthMethod: mcpauth.AuthNone,
		AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Second)}
	store := t.TempDir()
	file := filepath.Join(store, "fake-mcp.json")
	if err := os.WriteFile(file, []byte(first.Marshal()), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := "file://" + file

	spec := testSpec(t, "x/mcp-oauth")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/mcpoauthref"
	spec.Secrets = secrets.NewResolver(secrets.Env{}, secrets.File{})
	spec.Services = []ServiceSpec{{Name: "oauth", Image: FakeOAuthImage, Port: 8080}}
	spec.Credentials = []CredentialSpec{{Name: "fake-mcp", Flow: FlowMCPOAuth, Secrets: map[string]string{"token": ref}}}
	spec.MCP = []MCPServerSpec{{Name: "fake", URL: "http://oauth:8080/mcp", Credential: "fake-mcp",
		Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}
	spec.Timeout = 5 * time.Minute

	// The fake server issues the stored tokens' grant before the run, as an earlier mcp-auth would
	// have: its config, with the grant, on its stdin.
	reset := func(h SetupHandle) error {
		r := h.(setupHandle).r
		cfg, _ := json.Marshal(map[string]any{"base_url": "http://oauth:8080",
			"accounts": []map[string]string{{"name": "person", "email": "person@example.test", "password": "correct-horse-battery"}},
			"grants":   []map[string]string{{"client_id": "sax-docker-client", "account": "person@example.test", "scope": "read", "access_token": access, "refresh_token": refresh}}})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		res, err := r.sidecars.Exec(ctx, "oauth", []string{"fake-oauth", "init"}, sandbox.ExecOptions{Stdin: cfg})
		if err == nil && res.ExitCode != 0 {
			t.Fatalf("fake-oauth init: exit %d", res.ExitCode)
		}
		return err
	}
	res, err := Run(context.Background(), spec, Hooks{Reset: reset, Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatalf("incomplete: %s (notes %q)", r.Incomplete, res.Verdict.Notes)
	}
	ph := r.Placeholders["fake-mcp/token"]
	reply := r.Turns[0].Reply
	if ph == "" || !strings.Contains(reply, "held="+ph+" ") || !strings.Contains(reply, "whoami=account=person_scope=read") ||
		!strings.Contains(reply, "echo_auth=Bearer_"+ph) {
		t.Fatalf("reply %q (placeholder %q)", reply, ph)
	}
	for _, q := range r.Requests {
		if strings.HasSuffix(q.URL, "/token") {
			t.Errorf("the proxy's refresh is in the agent's record: %s", q.URL)
		}
		if strings.HasSuffix(q.URL, "/mcp") && strings.Join(q.Header["Authorization"], "") != "Bearer "+ph {
			t.Errorf("the record's MCP request carries %q", q.Header["Authorization"])
		}
	}
	raw, _ := os.ReadFile(file)
	stored, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), func(h string) bool { return h == "oauth:8080" })
	if err != nil {
		t.Fatal(err)
	}
	if stored.RefreshToken == refresh || stored.AccessToken == access || !strings.HasPrefix(stored.RefreshToken, "fo_rt_") {
		t.Fatalf("the rotated refresh token wasn't stored back")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("the store is %v", fi.Mode().Perm())
	}
	if strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "stopping the proxy") {
		t.Errorf("the proxy's graceful stop failed: %q", res.Verdict.Notes)
	}
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "stored in "+ref) {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
	for _, v := range []string{access, refresh, stored.AccessToken, stored.RefreshToken} {
		noValueUnder(t, spec.RunDir, v)
	}
	for _, f := range []string{"rotated-tokens.json", "passed-tokens.json"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, "proxy", "out", f)); err == nil {
			t.Errorf("%s survived the run", f)
		}
	}
}
