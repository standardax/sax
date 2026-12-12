package runner

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/standardax/sax/internal/detect"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/secrets"
)

// oauthRun is a run with one MCP OAuth credential whose bundle reference is ref, and the proxy's
// RotatedFile holding rotated in its run folder (no sandbox: storeRotated reads the folder).
func oauthRun(t *testing.T, ref string, rotated []proxy.Rotated) *run {
	t.Helper()
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://mcp.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_OLDACCESS0123456789abcdef", RefreshToken: "fo_rt_OLDREFRESH0123456789abcdef",
		ExpiresAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Second)}
	r := &run{runDir: t.TempDir(), spec: Spec{Secrets: secrets.NewResolver(secrets.Env{}, secrets.File{})},
		store: secretStore{creds: map[string]*credRun{"m": {c: CredentialSpec{Name: "m", Flow: FlowMCPOAuth, Secrets: map[string]string{"token": ref}},
			real: map[string]string{"token": b.AccessToken}, oauth: &b, hidden: map[string]string{"refresh_token": b.RefreshToken}}}}}
	if rotated != nil {
		os.MkdirAll(filepath.Dir(rotatedPath(r.runDir)), 0o700)
		data, _ := json.Marshal(rotated)
		if err := os.WriteFile(rotatedPath(r.runDir), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// A rotated refresh token is written back to a file store as the whole bundle, the new tokens
// redacted from what the run keeps; nothing is written when nothing rotated.
func TestStoreRotatedWritesBack(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "m.json")
	ref := "file://" + file
	exp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	r := oauthRun(t, ref, []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef", ExpiresAt: exp}})
	r.storeRotated(context.Background())
	if r.oauthErr != nil {
		t.Fatal(r.oauthErr)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	b, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil)
	if err != nil || b.RefreshToken != "fo_rt_NEWREFRESH0123456789abcdef" || b.AccessToken != "fo_at_NEWACCESS0123456789abcdef" ||
		!b.ExpiresAt.Equal(exp) || b.TokenURL != "https://auth.vendor.test/token" {
		t.Fatalf("stored %+v, %v", b, err)
	}
	red := string(r.redact([]byte("x fo_rt_NEWREFRESH0123456789abcdef fo_at_NEWACCESS0123456789abcdef fo_rt_OLDREFRESH0123456789abcdef")))
	if strings.Contains(red, "fo_rt_") || strings.Contains(red, "fo_at_") {
		t.Errorf("not redacted: %s", red)
	}
	if !strings.Contains(strings.Join(r.notes, "\n"), "stored in "+ref) {
		t.Errorf("notes %q", r.notes)
	}

	// Not rotated (the server kept the refresh token): nothing written.
	file2 := filepath.Join(dir, "n.json")
	r = oauthRun(t, "file://"+file2, []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_OLDREFRESH0123456789abcdef"}})
	r.storeRotated(context.Background())
	if _, err := os.Stat(file2); err == nil || r.oauthErr != nil {
		t.Errorf("written without a rotation (%v)", r.oauthErr)
	}
}

// What fails loudly: a store that can't be written, and a refresh whose answer never came. A
// refused refresh is a note telling the operator to authorize again.
func TestStoreRotatedFailures(t *testing.T) {
	r := oauthRun(t, "SOME_VAR", []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef"}})
	r.storeRotated(context.Background())
	if r.oauthErr == nil || !strings.Contains(r.oauthErr.Error(), "couldn't be stored in SOME_VAR") || strings.Contains(r.oauthErr.Error(), "fo_rt_") {
		t.Errorf("read-only: %v", r.oauthErr)
	}
	r = oauthRun(t, "file:///nowhere/x.json", []proxy.Rotated{{Credential: "m", RefreshToken: "fo_rt_OLDREFRESH0123456789abcdef", Pending: true}})
	r.storeRotated(context.Background())
	if r.oauthErr == nil || !strings.Contains(r.oauthErr.Error(), "got no answer") {
		t.Errorf("pending: %v", r.oauthErr)
	}
	r = oauthRun(t, "file:///nowhere/x.json", []proxy.Rotated{{Credential: "m", RefreshToken: "fo_rt_OLDREFRESH0123456789abcdef", Refused: "the token endpoint answered HTTP 400: invalid_grant"}})
	r.storeRotated(context.Background())
	if r.oauthErr != nil || !strings.Contains(strings.Join(r.notes, "\n"), "invalid_grant") {
		t.Errorf("refused: %v, %q", r.oauthErr, r.notes)
	}
	r = oauthRun(t, "SOME_VAR", nil)
	r.storeRotated(context.Background())
	if r.oauthErr != nil || len(r.notes) != 0 {
		t.Errorf("no refresh: %v %q", r.oauthErr, r.notes)
	}
}

// A saved run's redaction expands an MCP OAuth credential's bundle into its tokens and client
// secret, each redacted on its own.
func TestSavedRedactorExpandsTheBundle(t *testing.T) {
	b := mcpauth.Bundle{Resource: "https://mcp.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token", ClientID: "c",
		ClientSecret: "fo_secret_SAVED0123456789abcdef", AuthMethod: mcpauth.AuthBasic,
		AccessToken: "fo_at_SAVED0123456789abcdef", RefreshToken: "fo_rt_SAVED0123456789abcdef"}
	t.Setenv("SAX_TEST_SAVED_BUNDLE", b.Marshal())
	red, vals, err := SavedRedactor(context.Background(), []CredentialSpec{{Name: "m", Flow: FlowMCPOAuth, Secrets: map[string]string{"token": "SAX_TEST_SAVED_BUNDLE"}}}, nil, "", nil, detect.Config{})
	if err != nil {
		t.Fatal(err)
	}
	out := red.String("a fo_at_SAVED0123456789abcdef b fo_rt_SAVED0123456789abcdef c fo_secret_SAVED0123456789abcdef")
	if strings.Contains(out, "SAVED") {
		t.Errorf("not redacted: %s", out)
	}
	if len(vals) != 3 {
		t.Errorf("values %d, want 3", len(vals))
	}
}

// The host has no way to the token: Reset's client and Issue refuse an MCP OAuth credential.
func TestMCPOAuthHostRefusals(t *testing.T) {
	r := oauthRun(t, "SOME_VAR", nil)
	if _, err := r.client("m"); err == nil || !strings.Contains(err.Error(), "only the proxy holds") {
		t.Errorf("client: %v", err)
	}
	if err := (setupHandle{r: r}).Issue("m", map[string]string{"token": "fo_at_ISSUED0123456789abcdef"}); err == nil {
		t.Error("Issue replaced the token")
	}
}

// A refresh token the proxy rotated is stored back even when a later refresh was refused or left
// pending: the store's own is spent.
func TestStoreRotatedPersistsBeforeRefusedOrPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		rt   proxy.Rotated
		fail bool
	}{
		{"refused", proxy.Rotated{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef", Refused: "the token endpoint answered HTTP 400: invalid_grant"}, false},
		{"pending", proxy.Rotated{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef", Pending: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "m.json")
			r := oauthRun(t, "file://"+file, []proxy.Rotated{tc.rt})
			r.storeRotated(context.Background())
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("not stored back: %v", err)
			}
			if b, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil); err != nil || b.RefreshToken != tc.rt.RefreshToken {
				t.Fatalf("stored %+v %v", b, err)
			}
			if (r.oauthErr != nil) != tc.fail {
				t.Errorf("error %v, want failure %t", r.oauthErr, tc.fail)
			}
		})
	}
}

// Every token the proxy listed as seen (an earlier refresh's) is redacted, not only the last.
func TestStoreRotatedRedactsEarlierTokens(t *testing.T) {
	r := oauthRun(t, "file://"+filepath.Join(t.TempDir(), "m.json"), []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_SECONDACCESS0123456789abc", RefreshToken: "fo_rt_SECONDREFRESH0123456789ab",
		Seen: []string{"fo_at_FIRSTACCESS0123456789abcd", "fo_rt_FIRSTREFRESH0123456789abc"}}})
	r.storeRotated(context.Background())
	if out := string(r.redact([]byte("fo_at_FIRSTACCESS0123456789abcd fo_rt_FIRSTREFRESH0123456789abc"))); strings.Contains(out, "FIRST") {
		t.Errorf("not redacted: %s", out)
	}
}

type captureLocker struct{ names []string }

func (c *captureLocker) Acquire(_ context.Context, names []string) (func(), error) {
	c.names = append(c.names, names...)
	return func() {}, nil
}

// Runs sharing an MCP OAuth credential's stored token never overlap: its reference is an
// Exclusive name of every run that holds it, and the token is read afresh once it's held.
func TestMCPOAuthLocksItsReference(t *testing.T) {
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://mcp.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_LOCKACCESS0123456789abcdef", RefreshToken: "fo_rt_LOCKREFRESH0123456789abcde"}
	t.Setenv("SAX_TEST_LOCK_BUNDLE", b.Marshal())
	spec := testSpec(t, "x/lock")
	spec.Credentials = []CredentialSpec{{Name: "m", Flow: FlowMCPOAuth, Secrets: map[string]string{"token": "SAX_TEST_LOCK_BUNDLE"}}}
	l := &captureLocker{}
	spec.Locks = l
	runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	if !slices.Contains(l.names, "mcp-oauth SAX_TEST_LOCK_BUNDLE") {
		t.Errorf("locked %q", l.names)
	}
}

// stopInstance records the order of the runner's calls at Stop and the time left on Stop's context.
type stopInstance struct {
	sandboxtest.Fake
	calls   []string
	stopFor time.Duration
	rotated []byte
}

func (s *stopInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	if name == proxy.RotatedFile {
		s.calls = append(s.calls, "read rotated")
		return s.rotated, nil
	}
	return nil, fs.ErrNotExist
}
func (s *stopInstance) Kill(context.Context) error { s.calls = append(s.calls, "kill"); return nil }
func (s *stopInstance) StopProxy(_ context.Context, grace time.Duration) error {
	s.calls = append(s.calls, "stop proxy")
	if grace <= proxy.ShutdownGrace {
		s.calls = append(s.calls, "grace too short")
	}
	return nil
}
func (s *stopInstance) Stop(ctx context.Context) error {
	s.calls = append(s.calls, "stop")
	if d, ok := ctx.Deadline(); ok {
		s.stopFor = time.Until(d)
	}
	return nil
}

// At Stop, the agent is killed and the proxy stopped gracefully (waiting out a refresh in flight)
// before its list of refreshed tokens is read; Stop then gets a context of its own, whatever
// storing the token took.
func TestStopWaitsForTheProxyBeforeReadingRotations(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.json")
	r := oauthRun(t, "file://"+file, nil)
	data, _ := json.Marshal([]proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef"}})
	sb := &stopInstance{rotated: data}
	r.sb = sb
	r.stop()
	// The agent is killed and the proxy stopped first, once, before the read of its files: one
	// read, for redaction and the write-back both.
	want := []string{"kill", "stop proxy", "read rotated", "stop"}
	if strings.Join(sb.calls, ",") != strings.Join(want, ",") {
		t.Errorf("calls %v, want %v", sb.calls, want)
	}
	if sb.stopFor < 100*time.Second {
		t.Errorf("Stop had %v left", sb.stopFor)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("not stored back: %v", err)
	}
}

// leakyFile is a file source whose write fails with an error quoting the value.
type leakyFile struct{ secrets.File }

func (leakyFile) Write(_ context.Context, ref, value string) error {
	return errors.New("couldn't write " + value)
}

// The run's error never quotes a token, even when a store's error does.
func TestOAuthErrorIsRedacted(t *testing.T) {
	r := oauthRun(t, "file:///x/m.json", []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef"}})
	r.spec.Secrets = secrets.NewResolver(secrets.Env{}, leakyFile{})
	r.storeRotated(context.Background())
	if r.oauthErr == nil {
		t.Fatal("no error")
	}
	for _, s := range append([]string{r.runError().Error()}, r.notes...) {
		if strings.Contains(s, "fo_rt_") || strings.Contains(s, "fo_at_") {
			t.Errorf("a token in %q", s)
		}
	}
}

// The token is read afresh once the run holds its lock, not from an earlier read's cache; the
// proxy is told the server's header keys; an SSE server is refused.
func TestLoadMCPOAuth(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "m.json")
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: "https://mcp.vendor.test/mcp", TokenURL: "https://auth.vendor.test/token",
		ClientID: "c", AuthMethod: mcpauth.AuthNone, AccessToken: "fo_at_FIRST0123456789abcdef", RefreshToken: "fo_rt_FIRST0123456789abcdef"}
	os.WriteFile(file, []byte(b.Marshal()), 0o600)
	res := secrets.NewResolver(secrets.Env{}, secrets.File{})
	res.Get(context.Background(), "file://"+file) // cached
	b.AccessToken = "fo_at_SECOND0123456789abcdef"
	os.WriteFile(file, []byte(b.Marshal()), 0o600)
	cred := CredentialSpec{Name: "m", Flow: FlowMCPOAuth, Secrets: map[string]string{"token": "file://" + file}}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	r := &run{ctx: context.Background(), runDir: dir, h: lookupHarness("claude-code"), rec: &rec.Record{}, store: secretStore{creds: map[string]*credRun{}},
		spec: Spec{Secrets: res, KeyEnv: "ANTHROPIC_API_KEY", Credentials: []CredentialSpec{cred},
			MCP: []MCPServerSpec{{Name: "m", URL: "https://mcp.vendor.test/mcp", Credential: "m", Header: map[string]string{"X-Api-Token": "{{ .token }}", "X-Other": "x"}}}}}
	if err := r.loadCredentials(); err != nil {
		t.Fatal(err)
	}
	if got := r.store.creds["m"].real["token"]; got != "fo_at_SECOND0123456789abcdef" {
		t.Errorf("read %q, a stale cached token", got)
	}
	pc, err := proxyCredential(r.store.creds["m"])
	if err != nil || strings.Join(pc.Headers, ",") != "X-Api-Token" {
		t.Errorf("headers %v %v", pc.Headers, err)
	}
	b.Resource = "https://mcp.vendor.test/sse"
	os.WriteFile(file, []byte(b.Marshal()), 0o600)
	r.spec.MCP[0].URL = b.Resource
	r.store.creds = map[string]*credRun{}
	if err := r.loadCredentials(); err == nil || !strings.Contains(err.Error(), "SSE") {
		t.Errorf("an SSE server: %v", err)
	}
}

// Every run, not only one with MCP OAuth, kills the agent and stops the proxy before the last
// read of its files: no token is passed after the list is read.
func TestStopQuiescesBeforeTheLastRead(t *testing.T) {
	sb := &stopInstance{}
	r := &run{rec: &rec.Record{}, runDir: t.TempDir(), sb: sb}
	r.stop()
	if got := strings.Join(sb.calls, ","); got != "kill,stop proxy,stop" {
		t.Errorf("calls %s", got)
	}
}

// One stored token takes one lock however its reference is spelled; an empty URL path is "/";
// a header written {{ .token }} is swapped like {{.token}}.
func TestMCPOAuthSpellings(t *testing.T) {
	linkGCPSM(t)
	dir := t.TempDir()
	real := filepath.Join(dir, "token.json")
	os.WriteFile(real, []byte("{}"), 0o600)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	lock := func(ref string) string {
		return mcpOAuthLocks([]CredentialSpec{{Name: "m", Flow: FlowMCPOAuth, Secrets: map[string]string{MCPOAuthPart: ref}}})[0]
	}
	if lock("gcpsm://my-project/tok") != lock("gcpsm://my-project/tok/latest") {
		t.Error("gcpsm's latest version locks apart from the bare name")
	}
	if lock("file://"+link) != lock("file://"+real) {
		t.Error("a symlinked token file locks apart from its target")
	}
	if lock("gcpsm://my-project/tok/3") == lock("gcpsm://my-project/tok") {
		t.Error("a pinned version locks with the latest")
	}
	if !sameURL("https://mcp.vendor.test", "https://mcp.vendor.test/") {
		t.Error("an empty path isn't /")
	}
}

// A read of the rotated tokens before the proxy stopped isn't the one stored back: the read
// after quiesce is.
func TestStoreRotatedUsesTheReadAfterQuiesce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.json")
	r := oauthRun(t, "file://"+file, nil)
	early, _ := json.Marshal([]proxy.Rotated{{Credential: "m", AccessToken: "fo_at_MIDACCESS0123456789abcdef", RefreshToken: "fo_rt_MIDREFRESH0123456789abcdef"}})
	sb := &stopInstance{rotated: early}
	r.sb = sb
	r.readRotated() // during the run
	sb.rotated, _ = json.Marshal([]proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef"}})
	r.stop()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := mcpauth.ParseBundle(strings.TrimSpace(string(raw)), nil); err != nil || b.RefreshToken != "fo_rt_NEWREFRESH0123456789abcdef" {
		t.Fatalf("stored %+v, %v", b, err)
	}
}

// A run that lost its lock doesn't write a rotated refresh token back (another host may hold
// the token now): it fails, naming what to run; the tokens are still redacted.
func TestStoreRotatedSkipsWriteBackAfterALostLock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "m.json")
	r := oauthRun(t, "file://"+file, []proxy.Rotated{{Credential: "m", AccessToken: "fo_at_NEWACCESS0123456789abcdef", RefreshToken: "fo_rt_NEWREFRESH0123456789abcdef"}})
	r.lockLost.Store(true)
	r.storeRotated(context.Background())
	if _, err := os.Stat(file); err == nil {
		t.Fatal("written back after the lock was lost")
	}
	if r.oauthErr == nil || !strings.Contains(r.oauthErr.Error(), "lost its lock") || !strings.Contains(r.oauthErr.Error(), "mcp-auth -out file://") {
		t.Fatalf("err %v", r.oauthErr)
	}
	if red := string(r.redact([]byte("fo_rt_NEWREFRESH0123456789abcdef"))); strings.Contains(red, "fo_rt_") {
		t.Errorf("not redacted: %s", red)
	}
}
