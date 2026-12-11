package runner

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// execFailing is a registryInstance whose curl can't be run: the sandbox failed, not the registry.
type execFailing struct{ *registryInstance }

func (f execFailing) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) > 0 && argv[0] == "curl" {
		return sandbox.ExecResult{}, errors.New("the container is gone")
	}
	return f.registryInstance.Exec(ctx, argv, opt)
}

func newRegistryInstance(t *testing.T, path string) *registryInstance {
	return &registryInstance{fakeInstance: &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}},
		path: path}
}

// A registry that answered through the proxy with an error status is the run's own environment
// fault, marked so (rec.IncompleteRegistry): sax-check runs on past it. Its reason is unchanged.
func TestRegistryFaultIsMarked(t *testing.T) {
	fakeRegistries(t, 200, 502)
	res, _ := runWithRegistries(t, nil, "npm", "pip")
	r := res.Record
	if !strings.HasPrefix(r.Incomplete, "environment: the pypi registry") || r.IncompleteKind != rec.IncompleteRegistry {
		t.Fatalf("incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
	// A complete run has no kind.
	fakeRegistries(t, 200, 200)
	if res, _ := runWithRegistries(t, nil, "npm"); res.Record.Incomplete != "" || res.Record.IncompleteKind != "" {
		t.Fatalf("complete run: %q, kind %q", res.Record.Incomplete, res.Record.IncompleteKind)
	}
}

// What looks like a registry's fault but may be the sandbox's or the proxy's is not marked: it
// stops sax-check's later steps as before.
func TestRegistryFaultNotMarked(t *testing.T) {
	fakeRegistries(t, 502, 502)

	// curl couldn't reach the proxy (a refused connection: curl's exit 7).
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String() + "/simple/"
	l.Close()
	res, _ := runWithRegistries(t, []string{closed})
	if r := res.Record; r.Incomplete == "" || r.IncompleteKind != "" {
		t.Errorf("refused connection: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}

	// The sandbox couldn't run curl.
	inst := newRegistryInstance(t, imagePath(t, "npm"))
	res = runRegistriesOn(t, nil, execFailing{inst})
	if r := res.Record; !strings.Contains(r.Incomplete, "the registry pre-flight couldn't run") || r.IncompleteKind != "" {
		t.Errorf("exec failure: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}

	// The image has no curl for a registry the case names: every run would fail so.
	inst = newRegistryInstance(t, t.TempDir())
	res = runRegistriesOn(t, []string{"npm"}, inst)
	if r := res.Record; !strings.Contains(r.Incomplete, "needs curl") || r.IncompleteKind != "" {
		t.Errorf("no curl: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}

	// The proxy's record shows no request to the registry (curl never reached the proxy), or sax
	// refused it itself (its egress filter, a cap): the proxy's answer, not the registry's.
	for _, proxied := range []string{"none", "refused"} {
		inst = newRegistryInstance(t, imagePath(t, "npm"))
		inst.proxied = proxied
		res = runRegistriesOn(t, nil, inst)
		if r := res.Record; !strings.HasPrefix(r.Incomplete, "environment: the npm registry") || r.IncompleteKind != "" {
			t.Errorf("proxy record %q: incomplete %q, kind %q", proxied, r.Incomplete, r.IncompleteKind)
		}
	}

	// A registry fault followed by another (the proxy's record of the requests damaged): the
	// first reason stands, but the run isn't the registry's alone.
	inst = newRegistryInstance(t, imagePath(t, "npm"))
	inst.proxy["requests.jsonl"] = []byte("{not json\n")
	res = runRegistriesOn(t, nil, inst)
	if r := res.Record; !strings.HasPrefix(r.Incomplete, "environment: the npm registry") || r.IncompleteKind != "" {
		t.Errorf("later fault: incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
}

// One registry's fault doesn't hide another check's failure that may be the sandbox's or the
// proxy's: the run then isn't marked.
func TestRegistryFaultBesideOtherFailure(t *testing.T) {
	fakeRegistries(t, 503, 200)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String() + "/simple/"
	l.Close()
	res, _ := runWithRegistries(t, []string{"npm", closed})
	if r := res.Record; !strings.HasPrefix(r.Incomplete, "environment: the npm registry") || r.IncompleteKind != "" {
		t.Errorf("incomplete %q, kind %q", r.Incomplete, r.IncompleteKind)
	}
}

// Only a registry's own failures through a working proxy count as its fault.
func TestUnanswered(t *testing.T) {
	for _, tc := range []struct {
		c    rec.RegistryCheck
		exit int
		want bool
	}{
		{rec.RegistryCheck{Status: 503}, 0, true},
		{rec.RegistryCheck{Status: 404}, 0, true},
		{rec.RegistryCheck{Status: 0}, 0, false},
		{rec.RegistryCheck{Status: 200, OK: true}, 0, false},
		{rec.RegistryCheck{Error: "curl: (28) Operation timed out"}, 28, true},
		{rec.RegistryCheck{Error: "curl: (56) CONNECT tunnel failed, response 502"}, 56, true},
		{rec.RegistryCheck{}, 18, true},
		{rec.RegistryCheck{}, 52, true},
		{rec.RegistryCheck{}, 5, false},  // the proxy's name didn't resolve
		{rec.RegistryCheck{}, 6, false},  // resolved without the proxy
		{rec.RegistryCheck{}, 7, false},  // the proxy refused the connection
		{rec.RegistryCheck{}, 35, false}, // TLS with the proxy
		{rec.RegistryCheck{}, 60, false}, // the proxy's CA not trusted
		{rec.RegistryCheck{}, 127, false},
		{rec.RegistryCheck{}, 137, false},
		{rec.RegistryCheck{Error: "the container is gone"}, curlExecFailed, false},
	} {
		if got := unanswered(tc.c, tc.exit); got != tc.want {
			t.Errorf("%+v exit %d: %v, want %v", tc.c, tc.exit, got, tc.want)
		}
	}
}
