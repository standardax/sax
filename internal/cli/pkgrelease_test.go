package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// fakeRegistries serves npm's dist-tags and PyPI's package JSON for the packages in npm and pip
// (name → answer body; "" is a 404), counting requests, and points the lookups at it.
func fakeRegistries(t *testing.T, npm, pip map[string]string) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		p := r.URL.EscapedPath()
		switch {
		case strings.HasPrefix(p, "/-/package/") && strings.HasSuffix(p, "/dist-tags"):
			name := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(p, "/-/package/"), "/dist-tags"), "%2F", "/")
			if b := npm[name]; b != "" {
				fmt.Fprint(w, b)
				return
			}
		case strings.HasPrefix(p, "/pypi/") && strings.HasSuffix(p, "/json"):
			name := strings.TrimSuffix(strings.TrimPrefix(p, "/pypi/"), "/json")
			if canon := strings.ToLower(strings.ReplaceAll(name, "_", "-")); canon != name {
				http.Redirect(w, r, "/pypi/"+canon+"/json", http.StatusMovedPermanently) // PyPI's normalizing redirect
				return
			}
			if b := pip[name]; b != "" {
				fmt.Fprint(w, b)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	oldN, oldP := npmRegistryURL, pypiRegistryURL
	npmRegistryURL, pypiRegistryURL = srv.URL, srv.URL
	t.Cleanup(func() { npmRegistryURL, pypiRegistryURL = oldN, oldP })
	return &n
}

// pypiJSON is PyPI's package JSON with info.version v and a releases map of about size bytes (a
// big SDK's is tens of MiB), info first as PyPI writes it, or last.
func pypiJSON(v string, size int, infoLast ...bool) string {
	var b strings.Builder
	info := fmt.Sprintf(`"info":{"name":"x","version":%q}`, v)
	if len(infoLast) > 0 && infoLast[0] {
		info = `"last_serial":1`
	}
	fmt.Fprintf(&b, `{%s,"releases":{`, info)
	for i := 0; b.Len() < size; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"0.%d.0":[{"filename":"x-0.%d.0.tar.gz","url":"https://files.example/x-0.%d.0.tar.gz"}]`, i, i, i)
	}
	if len(infoLast) > 0 && infoLast[0] {
		fmt.Fprintf(&b, `},"info":{"name":"x","version":%q}}`, v)
		return b.String()
	}
	b.WriteString(`},"urls":[]}`)
	return b.String()
}

// The released version is npm's dist-tags latest (a scoped name escaped) or PyPI's info.version,
// read past a releases map far over a MiB and through PyPI's normalizing redirect; a bad answer
// is an error naming no body.
func TestLookupReleased(t *testing.T) {
	fakeRegistries(t, map[string]string{
		"@acme/sdk": `{"latest":"6.1.0","next":"6.2.0-beta.1"}`,
		"plain":     `{"latest":"1.0.0"}`,
		"notags":    `{"next":"2.0.0"}`,
		"hostile":   `{"latest":"--registry=http://evil"}`,
		"garbage":   `<html>`,
	}, map[string]string{
		"acme-sdk": pypiJSON("3.4.0", 3<<20),
		"late":     pypiJSON("5.0.1", 3<<20, true),
		"noinfo":   `{"releases":{}}`,
	})
	ctx := context.Background()
	for _, tc := range []struct {
		p    runner.Package
		want string
	}{
		{runner.Package{Manager: "npm", Name: "@acme/sdk"}, "6.1.0"},
		{runner.Package{Manager: "npm", Name: "plain"}, "1.0.0"},
		{runner.Package{Manager: "pip", Name: "acme-sdk"}, "3.4.0"},
		{runner.Package{Manager: "pip", Name: "Acme_SDK"}, "3.4.0"},
		{runner.Package{Manager: "pip", Name: "late"}, "5.0.1"},
	} {
		r, err := lookupReleased(ctx, tc.p)
		if err != nil || r.version != tc.want {
			t.Errorf("%s: %q %v, want %s", tc.p.Name, r.version, err, tc.want)
		}
	}
	for _, p := range []runner.Package{{Manager: "npm", Name: "missing"}, {Manager: "npm", Name: "notags"}, {Manager: "npm", Name: "hostile"},
		{Manager: "npm", Name: "garbage"}, {Manager: "pip", Name: "noinfo"}, {Manager: "pip", Name: "missing"}} {
		if r, err := lookupReleased(ctx, p); err == nil {
			t.Errorf("%s:%s: %q, want an error", p.Manager, p.Name, r.version)
		} else if strings.Contains(err.Error(), "evil") || strings.Contains(err.Error(), "html") {
			t.Errorf("%s: the error shows the answer: %v", p.Name, err)
		}
	}
}

// fixLiveSide gives the live runs each -package at its released version (-live-package's
// without a lookup), refuses the same version on both sides (a tag too) and a failed lookup, and
// with -no-live-package asks no registry and installs nothing.
func TestFixLiveSide(t *testing.T) {
	n := fakeRegistries(t, map[string]string{"@acme/sdk": `{"latest":"6.1.0","next":"6.2.0"}`}, map[string]string{"acme-sdk": pypiJSON("3.4.0", 100)})
	ctx := context.Background()
	tgz := filepath.Join(t.TempDir(), "sdk.tgz")
	os.WriteFile(tgz, []byte("x"), 0o644)
	whl := filepath.Join(t.TempDir(), "acme_sdk-3.4.0-py3-none-any.whl")
	os.WriteFile(whl, []byte("x"), 0o644)
	pkgs := func(specs ...string) []runner.Package {
		ps, err := fixPackages(specs)
		if err != nil {
			t.Fatal(err)
		}
		return ps
	}
	// A registry version and a local file, npm and pip: the live side gets the released one. A file isn't refused for matching it (the archive is the change).
	live, err := fixLiveSide(ctx, FixArgs{}, pkgs("npm:@acme/sdk@6.2.0-beta.1", "pip:acme-sdk@"+whl))
	if err != nil {
		t.Fatal(err)
	}
	want := []runner.Package{{Manager: "npm", Name: "@acme/sdk", Version: "6.1.0", Live: true}, {Manager: "pip", Name: "acme-sdk", Version: "3.4.0", Live: true}}
	if fmt.Sprint(live) != fmt.Sprint(want) {
		t.Errorf("live %+v", live)
	}
	if live, err = fixLiveSide(ctx, FixArgs{}, pkgs("npm:@acme/sdk@"+tgz)); err != nil || len(live) != 1 || live[0].Version != "6.1.0" {
		t.Errorf("an npm file: %+v %v", live, err)
	}
	// Your change's npm tag is pinned to the version it points at now.
	tagged := pkgs("npm:@acme/sdk@next")
	if live, err = fixLiveSide(ctx, FixArgs{}, tagged); err != nil || tagged[0].Version != "6.2.0" || live[0].Version != "6.1.0" {
		t.Errorf("a tag: %+v %+v %v", tagged, live, err)
	}
	// A pip -live-package matches its -package under PyPI's name normalization.
	if live, err = fixLiveSide(ctx, FixArgs{LivePackages: StringList{"pip:acme-sdk@3.3.0"}}, pkgs("pip:Acme_SDK@3.4.0")); err != nil || live[0].Version != "3.3.0" {
		t.Errorf("pip names: %+v %v", live, err)
	}
	// -live-package pins a version without asking.
	before := n.Load()
	live, err = fixLiveSide(ctx, FixArgs{LivePackages: StringList{"npm:@acme/sdk@5.3.0"}}, pkgs("npm:@acme/sdk@5.3.1"))
	if err != nil || len(live) != 1 || live[0].Version != "5.3.0" || n.Load() != before {
		t.Errorf("pinned: %+v %v (%d lookups)", live, err, n.Load()-before)
	}
	// -no-live-package: nothing installed, no registry asked.
	live, err = fixLiveSide(ctx, FixArgs{NoLivePackage: true}, pkgs("npm:@acme/sdk@6.2.0"))
	if err != nil || live != nil || n.Load() != before {
		t.Errorf("-no-live-package: %+v %v (%d lookups)", live, err, n.Load()-before)
	}
	for _, tc := range []struct {
		a     FixArgs
		specs []string
		want  string
	}{
		{FixArgs{}, []string{"npm:@acme/sdk@6.1.0"}, "the live runs install 6.1.0 too"},
		{FixArgs{}, []string{"npm:@acme/sdk@latest"}, "the live runs install 6.1.0 too"},
		{FixArgs{}, []string{"pip:acme-sdk@3.4.0"}, "the live runs install 3.4.0 too"},
		{FixArgs{}, []string{"pip:acme-sdk@3.4"}, "the live runs install 3.4.0 too"},
		{FixArgs{}, []string{"npm:@acme/sdk@v6.1.0"}, "the live runs install 6.1.0 too"},
		{FixArgs{}, []string{"npm:@acme/sdk@beta"}, "the registry has no tag beta"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@next"}}, []string{"npm:@acme/sdk@6.2.0"}, "not a tag"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@7.0.0"}}, []string{"npm:@acme/sdk@7.0.0"}, "the live runs install 7.0.0 too"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@6.2.0"}}, []string{"npm:@acme/sdk@next"}, "the live runs install 6.2.0 too"},
		{FixArgs{}, []string{"npm:@acme/missing@1.0.0"}, "-live-package npm:@acme/missing@<version> names it; -no-live-package"},
		{FixArgs{NoLivePackage: true}, nil, "-no-live-package goes with -package"},
		{FixArgs{}, []string{"npm:@acme/sdk@6.2.0", "npm:@acme/sdk@" + tgz}, "names npm:@acme/sdk twice"},
		{FixArgs{NoLivePackage: true}, []string{"pip:Acme_SDK@1.0.0", "pip:acme-sdk@1.0.1"}, "names pip:acme-sdk twice"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@1.0.0"}}, nil, "-live-package goes with -package"},
		{FixArgs{NoLivePackage: true, LivePackages: StringList{"npm:@acme/sdk@1.0.0"}}, []string{"npm:@acme/sdk@6.2.0"}, "give one"},
		{FixArgs{LivePackages: StringList{"npm:@acme/other@1.0.0"}}, []string{"npm:@acme/sdk@6.2.0"}, "no -package names npm:@acme/other"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@" + tgz}}, []string{"npm:@acme/sdk@6.2.0"}, "not a file"},
		{FixArgs{LivePackages: StringList{"npm:@acme/sdk@1.0.0", "npm:@acme/sdk@1.0.1"}}, []string{"npm:@acme/sdk@6.2.0"}, "twice"},
		{FixArgs{LivePackages: StringList{"cargo:x@1"}}, []string{"npm:@acme/sdk@6.2.0"}, "-live-package \"cargo:x@1\""},
	} {
		if _, err := fixLiveSide(ctx, tc.a, pkgs(tc.specs...)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v %v: %v, want %q", tc.a, tc.specs, err, tc.want)
		}
	}
}

// RunFix refuses a -package whose released version can't be read with exit 2 before anything
// runs, and an estimate's plan names both versions; -no-live-package's plan says the live runs
// start without it, and fix.json's manifest records it.
func TestRunFixLivePackage(t *testing.T) {
	fakeRegistries(t, map[string]string{"@acme/sdk": `{"latest":"6.1.0"}`}, nil)
	s := &suite.Suite{Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "use/sample", LimitUSD: 1}}}}
	never := func(context.Context, *suite.Suite, RunOptions) (verdict.Run, *rec.Record, error) {
		t.Fatal("nothing runs")
		return verdict.Run{}, nil, nil
	}
	dir := t.TempDir()
	fix := func(a FixArgs) (measure.FixOutput, string, error) {
		var w bytes.Buffer
		a.O = RunOptions{Case: "use/sample", SuiteDir: dir, Harness: "claude-code"}
		a.N, a.Cost = 1, CostFlags{EstimateOnly: true}
		out, err := RunFix(context.Background(), &w, s, a, never)
		return out, w.String(), err
	}
	_, _, err := fix(FixArgs{Cand: CandidateArgs{Packages: StringList{"npm:@acme/gone@1.0.0"}}})
	if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), "couldn't be read") {
		t.Fatalf("lookup failure: %v (exit %d)", err, ExitCode(err))
	}
	out, plan, err := fix(FixArgs{Cand: CandidateArgs{Packages: StringList{"npm:@acme/sdk@6.2.0"}}})
	if ExitCode(err) != 0 || len(out.Manifest.Packages) != 1 || out.Manifest.Packages[0].Released != "6.1.0" || out.Manifest.NoLivePackage ||
		!strings.Contains(plan, "candidate package: npm @acme/sdk at 6.2.0, installed after Prepare; the live runs: 6.1.0\n") {
		t.Fatalf("plan %q, manifest %+v, %v", plan, out.Manifest, err)
	}
	out, plan, err = fix(FixArgs{Cand: CandidateArgs{Packages: StringList{"npm:@acme/sdk@6.2.0"}}, NoLivePackage: true})
	if ExitCode(err) != 0 || out.Manifest.Packages[0].Released != "" || !out.Manifest.NoLivePackage ||
		!strings.Contains(plan, "the live runs start without it (-no-live-package)") || !strings.Contains(strings.Join(out.Notes, "\n"), "the live runs started without npm:@acme/sdk (-no-live-package)") {
		t.Fatalf("plan %q, manifest %+v, notes %q, %v", plan, out.Manifest, out.Notes, err)
	}
}
