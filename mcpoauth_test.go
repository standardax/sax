package sax

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/fakeoauth"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/secrets/onepassword"
)

const (
	mcpTestEmail    = "person@example.test"
	mcpTestPassword = "correct-horse-battery"
)

// outsideRepo is a temporary folder outside every git working tree (file references refuse one
// inside).
func outsideRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for p := d; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			t.Skipf("the temporary folder %s is inside a git working tree", d)
		}
		if filepath.Dir(p) == p {
			return d
		}
	}
}

// fakeTLS is the fake OAuth server over TLS on loopback.
func fakeTLS(t *testing.T) (*fakeoauth.Server, *httptest.Server) {
	t.Helper()
	fs := fakeoauth.New()
	srv := httptest.NewTLSServer(fs)
	t.Cleanup(srv.Close)
	if err := fs.Configure(fakeoauth.Config{BaseURL: srv.URL, Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}}}); err != nil {
		t.Fatal(err)
	}
	return fs, srv
}

// mcp-auth runs the flow against the fake server and stores the bundle in a 0600 file; what it
// prints holds no token; the browser is opened once, with a URL that holds no secret.
func TestMCPAuthCommandStoresTheToken(t *testing.T) {
	_, srv := fakeTLS(t)
	dir := outsideRepo(t)
	file := filepath.Join(dir, "trackwell.json")
	var opened []string
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Open: func(u string) error {
		opened = append(opened, u)
		loc, err := fakeoauth.Approve(srv.Client().Transport, u, mcpTestEmail, mcpTestPassword, true)
		if err != nil {
			return err
		}
		go http.Get(loc)
		return nil
	}}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", file, srv.URL + "/mcp"}, deps); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the stored file: %v %v", fi, err)
	}
	raw, _ := os.ReadFile(file)
	b, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Resource != srv.URL+"/mcp" || b.TokenURL != srv.URL+"/token" || b.RefreshToken == "" {
		t.Errorf("bundle %s %s", b.Resource, b.TokenURL)
	}
	if len(opened) != 1 {
		t.Errorf("the browser was opened %d times", len(opened))
	}
	printed := out.String() + errOut.String()
	for _, v := range b.Secrets() {
		if strings.Contains(printed, v) || strings.Contains(opened[0], v) {
			t.Errorf("a token was printed or put in the URL")
		}
	}
	if !strings.Contains(out.String(), `Flow: sax.MCPOAuth{}`) || !strings.Contains(out.String(), "file://"+file) {
		t.Errorf("output: %s", out.String())
	}
}

// mcp-auth refuses before the browser opens: inside a run, with a store it can't write (a
// variable), with a file inside a git repository, and without -out.
func TestMCPAuthCommandRefusals(t *testing.T) {
	_, srv := fakeTLS(t)
	repo := outsideRepo(t)
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"inside a run", []string{"-out", filepath.Join(outsideRepo(t), "x.json"), srv.URL + "/mcp"}, map[string]string{"SAX_RUN_ID": "r1"}, "never inside a run"},
		{"a variable", []string{"-out", "TRACKWELL_TOKEN", srv.URL + "/mcp"}, nil, "can't be written"},
		{"inside a repository", []string{"-out", filepath.Join(repo, "x.json"), srv.URL + "/mcp"}, nil, "git working tree"},
		{"no -out", []string{srv.URL + "/mcp"}, nil, "usage"},
		{"plain http", []string{"-out", filepath.Join(outsideRepo(t), "y.json"), "http://mcp.example/mcp"}, nil, "HTTPS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(k string) string { return tc.env[k] },
				Open: func(string) error { t.Error("the browser opened"); return nil }}
			var out, errOut bytes.Buffer
			if code := mcpAuthMain(context.Background(), &out, &errOut, tc.args, deps); code == 0 || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(repo, "x.json")); err == nil {
		t.Error("a token file was written inside the repository")
	}
}

// mcpRunCase is a case whose agent calls a remote MCP server (the fake OAuth server's MCP endpoint
// at auth.vendor.test) with the header the runner configured for it.
func mcpRunCase(ref string, replies *[]string, mu *sync.Mutex, runDir string, t *testing.T) (Case, agentFunc) {
	cred := Credential{Name: "fake-mcp", Flow: MCPOAuth{}, Secrets: map[string]string{"token": ref}}
	c := Case{ID: "mcp/oauth", Wordings: []Wording{{ID: "w", Text: "go"}},
		World: World{MCP: []MCPServer{{Name: "fake", URL: "https://auth.vendor.test/mcp", Credential: &cred,
			Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {},
	}
	bearer := regexp.MustCompile(`Bearer ([A-Za-z0-9_\-.]+)`)
	play := func(turn string, cl *http.Client) string {
		// What the agent's MCP client was configured with: the header, as the runner wrote it.
		var header string
		filepath.WalkDir(runDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || header != "" {
				return nil
			}
			b, _ := os.ReadFile(p)
			if m := bearer.FindSubmatch(b); m != nil && bytes.Contains(b, []byte("auth.vendor.test/mcp")) {
				header = string(m[1])
			}
			return nil
		})
		if header == "" {
			t.Error("no MCP configuration with a bearer header")
			return "none"
		}
		for _, tool := range []string{"whoami", "echo_auth"} {
			req, _ := http.NewRequest("POST", "https://auth.vendor.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`"}}`))
			req.Header.Set("Authorization", "Bearer "+header)
			req.Header.Set("Content-Type", "application/json")
			resp, err := cl.Do(req)
			if err != nil {
				t.Errorf("the MCP call: %v", err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			mu.Lock()
			*replies = append(*replies, header+" "+string(b))
			mu.Unlock()
		}
		return "done"
	}
	return c, play
}

// The whole thing: a token stored by mcp-auth (its access token expired) is refreshed by the proxy
// on the MCP server's URL; the agent only ever holds the placeholder, and gets it back where the
// server echoes the real token; the rotated refresh token is stored back in the file, 0600; the
// run folder holds no real value, old or new.
func TestMCPOAuthRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	fsrv := fakeoauth.New()
	if err := fsrv.Configure(fakeoauth.Config{BaseURL: "https://auth.vendor.test",
		Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}},
		Clients:  []fakeoauth.Client{{ID: "fo_client_conf", Secret: "fo_secret_REALCLIENTSECRET0123456789"}},
		Grants: []fakeoauth.Grant{{Client: "fo_client_conf", Account: mcpTestEmail, Scope: "read",
			Access: "fo_at_REALFIRSTACCESS0123456789abcd", Refresh: "fo_rt_REALFIRSTREFRESH0123456789abc"}}}); err != nil {
		t.Fatal(err)
	}
	first := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", Indicator: "https://auth.vendor.test/mcp",
		Issuer: "https://auth.vendor.test", TokenURL: "https://auth.vendor.test/token", ClientID: "fo_client_conf",
		ClientSecret: "fo_secret_REALCLIENTSECRET0123456789", AuthMethod: mcpauth.AuthBasic,
		AccessToken: "fo_at_REALFIRSTACCESS0123456789abcd", RefreshToken: "fo_rt_REALFIRSTREFRESH0123456789abc",
		ExpiresAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Second)}
	file := filepath.Join(outsideRepo(t), "fake.json")
	if err := os.WriteFile(file, []byte(first.Marshal()), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(t.TempDir(), "run")
	var replies []string
	var mu sync.Mutex
	c, play := mcpRunCase("file://"+file, &replies, &mu, runDir, t)
	var configs []proxy.Config
	l := proxyLauncher(t, fsrv, play, &configs)
	v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if fsrv.Refreshes() != 1 {
		t.Errorf("%d refreshes, want 1", fsrv.Refreshes())
	}
	ph := configs[0].Credentials[0].Parts["token"].Placeholder
	if len(replies) != 2 || !strings.Contains(replies[0], "account=person") {
		t.Fatalf("replies %q", replies)
	}
	for _, r := range replies {
		if !strings.HasPrefix(r, ph+" ") || strings.Contains(r, "REAL") || strings.Contains(r, "fo_at_") && !strings.Contains(r, ph) {
			t.Errorf("the agent saw %q (placeholder %q)", r, ph)
		}
	}
	if !strings.Contains(replies[1], "Bearer "+ph) {
		t.Errorf("the echo: %q", replies[1])
	}
	// Stored back: the rotated refresh token, in the same 0600 file.
	raw, _ := os.ReadFile(file)
	stored, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RefreshToken == first.RefreshToken || stored.AccessToken == first.AccessToken || stored.TokenURL != first.TokenURL || stored.ClientSecret != first.ClientSecret {
		t.Fatalf("not stored back: %+v", stored)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v", fi.Mode().Perm())
	}
	// The stored refresh token works: the server takes it.
	if _, err := mcpauth.Refresh(context.Background(), &http.Client{Transport: fakeTransport(fsrv)}, stored, time.Now()); err != nil {
		t.Errorf("the stored refresh token: %v", err)
	}
	if !strings.Contains(strings.Join(v.Notes, "\n"), "the new one is stored in file://"+file) {
		t.Errorf("notes %q", v.Notes)
	}
	assertNothingKept(t, runDir, first.AccessToken, first.RefreshToken, first.ClientSecret, stored.AccessToken, stored.RefreshToken)
	for _, f := range []string{proxy.RotatedFile, proxy.PassedFile} {
		if _, err := os.Stat(filepath.Join(runDir, "proxy", "out", f)); err == nil {
			t.Errorf("%s survived the run", f)
		}
	}
}

// A rotated refresh token whose store can't be written (a variable) fails the run loudly: an
// error naming the credential and what to do, after the run is saved, redacted.
func TestMCPOAuthRunReadOnlyStoreFailsLoudly(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	fsrv := fakeoauth.New()
	fsrv.Configure(fakeoauth.Config{BaseURL: "https://auth.vendor.test",
		Accounts: []fakeoauth.Account{{Name: "person", Email: mcpTestEmail, Password: mcpTestPassword}},
		Grants:   []fakeoauth.Grant{{Client: "fo_client_pub", Account: mcpTestEmail, Refresh: "fo_rt_REALREADONLYREFRESH0123456789"}}})
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", Issuer: "https://auth.vendor.test",
		TokenURL: "https://auth.vendor.test/token", ClientID: "fo_client_pub", AuthMethod: mcpauth.AuthNone,
		AccessToken: "fo_at_REALEXPIREDACCESS0123456789ab", RefreshToken: "fo_rt_REALREADONLYREFRESH0123456789",
		ExpiresAt: time.Now().Add(-time.Hour).UTC().Truncate(time.Second)}
	t.Setenv("SAX_TEST_MCP_BUNDLE", b.Marshal())
	runDir := filepath.Join(t.TempDir(), "run")
	var replies []string
	var mu sync.Mutex
	c, play := mcpRunCase("SAX_TEST_MCP_BUNDLE", &replies, &mu, runDir, t)
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: proxyLauncher(t, fsrv, play, nil)})
	if err == nil || !strings.Contains(err.Error(), "fake-mcp") || !strings.Contains(err.Error(), "couldn't be stored") || !strings.Contains(err.Error(), "mcp-auth") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "fo_rt_") || strings.Contains(err.Error(), "fo_at_") {
		t.Fatalf("the error holds a token: %v", err)
	}
	vb, _ := os.ReadFile(filepath.Join(runDir, "verdict.json"))
	if !strings.Contains(string(vb), "couldn't be stored") {
		t.Errorf("verdict.json doesn't say so: %s", vb)
	}
	assertNothingKept(t, runDir, b.AccessToken, b.RefreshToken)
}

// A run never authorizes: a stored token that expired without a refresh token stops the run
// before it starts, telling the operator to run mcp-auth; an MCP server whose URL isn't the
// token's is refused too.
func TestMCPOAuthRunNeverAuthorizes(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://auth.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_REALEXPIRED0123456789abcdef",
		ExpiresAt: time.Now().Add(-time.Hour).UTC()}
	t.Setenv("SAX_TEST_MCP_EXPIRED", b.Marshal())
	var replies []string
	var mu sync.Mutex
	runDir := filepath.Join(t.TempDir(), "run")
	c, play := mcpRunCase("SAX_TEST_MCP_EXPIRED", &replies, &mu, runDir, t)
	started := false
	l := proxyLauncher(t, http.NotFoundHandler(), func(turn string, cl *http.Client) string { started = true; return play(turn, cl) }, nil)
	_, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err == nil || !strings.Contains(err.Error(), "run `<suite> mcp-auth") || started {
		t.Fatalf("started %t: %v", started, err)
	}
	b.RefreshToken = "fo_rt_REALREFRESH0123456789abcdef"
	b.Resource = "https://other.vendor.test/mcp"
	t.Setenv("SAX_TEST_MCP_EXPIRED", b.Marshal())
	_, _, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: filepath.Join(t.TempDir(), "run"), Launcher: l})
	if err == nil || !strings.Contains(err.Error(), "its token is for https://other.vendor.test/mcp") || started {
		t.Fatalf("started %t: %v", started, err)
	}
}

// validate: an MCP OAuth credential has one part, token, no Scope, and a remote server.
func TestMCPOAuthFindings(t *testing.T) {
	ok := Credential{Name: "m", Flow: MCPOAuth{}, Secrets: map[string]string{"token": "op://V/I/token"}}
	srv := func(cr *Credential) []MCPServer {
		return []MCPServer{{Name: "m", URL: "https://mcp.example/mcp", Credential: cr, Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}
	}
	if f := mcpFindings(Case{ID: "x", World: World{MCP: srv(&ok)}}); len(f) != 0 {
		t.Fatalf("findings %v", f)
	}
	bad := ok
	bad.Secrets = map[string]string{"key": "X", "token": "Y"}
	scoped := ok
	scoped.Scope = []Pattern{Host("mcp.example").Any()}
	for name, w := range map[string]World{
		"two parts":    {MCP: srv(&bad)},
		"a scope":      {MCP: srv(&scoped)},
		"no server":    {Credentials: []Credential{ok}},
		"local server": {MCP: []MCPServer{{Name: "m", Cmd: []string{"x"}, Credential: &ok}}},
		"sse server":   {MCP: []MCPServer{{Name: "m", URL: "https://mcp.example/sse", Credential: &ok}}},
	} {
		if f := mcpFindings(Case{ID: "x", World: w}); len(f) == 0 {
			t.Errorf("%s: no finding", name)
		}
	}
	if missing := unsupported(Case{World: World{MCP: srv(&ok)}}); len(missing) != 0 {
		t.Errorf("unsupported: %v", missing)
	}
}

// fakeTransport sends every request to the fake server, in process.
func fakeTransport(h http.Handler) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mcp-auth refuses a file in a folder that doesn't exist before opening the browser.
func TestMCPAuthRefusesAMissingFolder(t *testing.T) {
	_, srv := fakeTLS(t)
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Open: func(string) error { t.Error("the browser opened"); return nil }}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", filepath.Join(outsideRepo(t), "nope", "t.json"), srv.URL + "/mcp"}, deps); code != 2 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// A credential only an MCP server names is in the manifest (its flow, its reference, Live) and
// in the manifest's own redaction.
func TestManifestShowsAServersOnlyCredential(t *testing.T) {
	t.Setenv("SAX_TEST_MANIFEST_BUNDLE", mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://mcp.example/mcp", TokenURL: "https://auth.example/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_MANIFEST0123456789abcdef"}.Marshal())
	cred := Credential{Name: "trackwell", Flow: MCPOAuth{}, Live: true, Secrets: map[string]string{"token": "SAX_TEST_MANIFEST_BUNDLE"}}
	c := Case{ID: "m/x", Wordings: []Wording{{ID: "w", Text: "go"}}, World: World{MCP: []MCPServer{{Name: "trackwell", URL: "https://mcp.example/mcp",
		Credential: &cred, Header: map[string]string{"Authorization": "Bearer {{.token}}"}}}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	var out bytes.Buffer
	if err := Manifest(&out, NewSuite(Product{Name: "P"}, Cases(c)), []Case{c}, ManifestOptions{SuiteDir: t.TempDir(), JSON: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "MCP OAuth token") || !strings.Contains(out.String(), "SAX_TEST_MANIFEST_BUNDLE") {
		t.Errorf("the manifest leaves the credential out: %s", out.String())
	}
	if got := envRedactor(c)("x fo_at_MANIFEST0123456789abcdef"); strings.Contains(got, "MANIFEST") {
		t.Errorf("not redacted: %s", got)
	}
}

// mcp-auth checks a 1Password or Secret Manager reference online before the browser opens, so a
// token issued isn't lost to a store that would refuse it.
func TestMCPAuthPreflightsTheStore(t *testing.T) {
	linkOnePassword(t)
	_, srv := fakeTLS(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "op")
	os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$2\" = get ]; then echo '{\"id\":\"a\",\"fields\":[]}'; exit 0; fi\nexit 3\n"), 0o755)
	deps := mcpAuthDeps{Http: srv.Client(), Getenv: func(string) string { return "" }, Resolver: secrets.NewResolver(&onepassword.OnePassword{Bin: bin}),
		Open: func(string) error { t.Error("the browser opened"); return nil }}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-out", "op://Private/Trackwell/token", srv.URL + "/mcp"}, deps); code != 2 || !strings.Contains(errOut.String(), "no such field") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// Usage errors return 2 (never exit the process); flags after "--" are arguments, not flags.
func TestMCPAuthCommandUsage(t *testing.T) {
	deps := mcpAuthDeps{Getenv: func(string) string { return "" }, Open: func(string) error { t.Error("the browser opened"); return nil }}
	file := filepath.Join(outsideRepo(t), "t.json")
	for _, args := range [][]string{
		{"-out", file, "-no-such-flag", "https://mcp.example/mcp"},
		{"-out", file, "--", "https://mcp.example/mcp", "-no-browser"},
	} {
		var out, errOut bytes.Buffer
		if code := mcpAuthMain(context.Background(), &out, &errOut, args, deps); code != 2 {
			t.Errorf("%q: exit %d: %s", args, code, errOut.String())
		}
	}
}

// A credential's suggested name is the host's name, not a public suffix's label.
func TestCredName(t *testing.T) {
	for in, want := range map[string]string{
		"https://mcp.trackwell.example/mcp": "trackwell",
		"https://mcp.example.co.uk/mcp":     "example",
		"https://api.example.com.au:8443":   "example",
		"https://localhost:8443/mcp":        "localhost",
		"https://example.com":               "example",
	} {
		if got := credName(in); got != want {
			t.Errorf("credName(%q) = %q, want %q", in, got, want)
		}
	}
}

// -out given as a path becomes a file reference on Unix; on Windows it's refused saying why.
func TestMCPAuthOutRef(t *testing.T) {
	if ref, err := outRef("/home/me/t.json", "linux"); err != nil || ref != "file:///home/me/t.json" {
		t.Errorf("unix: %q %v", ref, err)
	}
	if ref, err := outRef("op://V/I/f", "windows"); err != nil || ref != "op://V/I/f" {
		t.Errorf("a reference: %q %v", ref, err)
	}
	for _, rel := range []string{"token.json", "./t", "dir/t"} {
		if _, err := outRef(rel, "linux"); err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Errorf("%s: %v", rel, err)
		}
	}
	if _, err := outRef(`C:\secrets\t.json`, "windows"); err == nil || !strings.Contains(err.Error(), "Unix") {
		t.Errorf("windows path: %v", err)
	}
}

// mcp-auth -h prints its flags to stdout and exits 0, before or after the server's URL; a flag it
// doesn't take says why on stderr and exits 2.
func TestMcpAuthHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"https://mcp.example/mcp", "-h"}} {
		var out, errOut bytes.Buffer
		if code := mcpAuthMain(context.Background(), &out, &errOut, args, mcpAuthDeps{}); code != 0 ||
			!strings.Contains(out.String(), "-out string") || errOut.Len() != 0 {
			t.Errorf("mcp-auth %v: exit %d; stdout %q; stderr %q", args, code, out.String(), errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := mcpAuthMain(context.Background(), &out, &errOut, []string{"-nope"}, mcpAuthDeps{}); code != 2 ||
		out.Len() != 0 || !strings.Contains(errOut.String(), "flag provided but not defined: -nope") {
		t.Errorf("mcp-auth -nope: exit %d; stdout %q; stderr %q", code, out.String(), errOut.String())
	}
}
