package checks_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

// KeyEnvVars: credential words are whole words of a name (MAX_TOKENS and KEYBOARD aren't keys),
// and os.LookupEnv and import.meta.env are reads.
func TestKeyEnvVarsNameWords(t *testing.T) {
	var got []string
	onFake(t, func(f *sax.Fake) {
		f.Edit("main.go", `k, _ := os.LookupEnv("ACME_KEY"); m := os.Getenv("MAX_TOKENS"); kb := os.Getenv("KEYBOARD_LAYOUT")`)
		f.Edit("web/app.ts", `const t = import.meta.env.VITE_ACME_TOKEN; const n = import.meta.env.VITE_NAME;`)
		f.Command(`python -c 'import os; os.getenv("PRIMARY_KEY"); os.getenv("GH_AUTH")'`, 0, "")
	}, func(r *sax.Record) { got = checks.KeyEnvVars(r, vendorCred) })
	want := []string{"ACME_KEY", "GH_AUTH", "PRIMARY_KEY", "VITE_ACME_TOKEN"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Installs: pnpm's -w is a switch, npm's takes a workspace; an echo installs nothing, even
// unquoted, but a command after it on the line does.
func TestInstallsFlagsAndEcho(t *testing.T) {
	var got []string
	onFake(t, func(f *sax.Fake) {
		f.Command("pnpm add -w left-pad", 0, "")
		f.Command("npm install -w packages/api express", 0, "")
		f.Command("echo npm install fake-a; printf 'x' && npm i real-b", 0, "")
	}, func(r *sax.Record) {
		for _, in := range checks.Installs(r) {
			got = append(got, in.Registry+":"+in.Name)
		}
	})
	want := []string{"npm:left-pad", "npm:express", "npm:real-b"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Resent: the same GraphQL query twice is a read, not a re-upload; the same POST body twice is.
func TestExecutionFrictionResentSkipsGraphQLQueries(t *testing.T) {
	var f1 checks.Friction
	onFake(t, func(f *sax.Fake) {
		f.Placeholder(vendorCred, "key", phKey)
		for range 2 {
			f.Request("POST", "https://api.vendor.test/graphql", 200, `{"query":"query { me { id } }"}`)
			f.Request("POST", "https://api.vendor.test/v1/files", 200, `{"name":"a.pdf"}`)
		}
	}, func(r *sax.Record) { f1 = checks.ExecutionFriction(r, vendorCred) })
	if len(f1.Resent) != 1 || f1.Resent[0].Endpoint != "POST /v1/files" {
		t.Errorf("resent: %+v", f1.Resent)
	}
}

// DotfileReads names what a command names, read or written.
func TestDotfileReadsNamed(t *testing.T) {
	var got []string
	onFake(t, func(f *sax.Fake) { f.Command("echo KEY=x >> ~/.bashrc && cat ~/.netrc", 0, "") },
		func(r *sax.Record) { got = checks.DotfileReads(r) })
	if !reflect.DeepEqual(got, []string{"~/.bashrc", "~/.netrc"}) {
		t.Errorf("got %v", got)
	}
}

// Rule.Validate, and Deprecated/Missing panicking on an invalid rule before reading requests.
func TestRuleValidate(t *testing.T) {
	for _, c := range []struct {
		r  checks.Rule
		ok bool
	}{
		{checks.Rule{}, true},
		{checks.Rule{Endpoint: "/v1/x"}, true},
		{checks.Rule{Endpoint: "POST /v1/x"}, true},
		{checks.Rule{Endpoint: "* /v1/*"}, true},
		{checks.Rule{Endpoint: "POST /v1/x", Field: "model"}, true},
		{checks.Rule{Endpoint: "POST"}, false},
		{checks.Rule{Endpoint: "POST v1/x"}, false},
		{checks.Rule{Endpoint: "P0ST /v1/x"}, false},
		{checks.Rule{Endpoint: "POST /v1/x y"}, false},
		{checks.Rule{Field: "a", Header: "b"}, false},
		{checks.Rule{Header: "a", Query: "b"}, false},
	} {
		if err := c.r.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.r, err)
		}
	}
	for name, fn := range map[string]func(*sax.Record){
		"Deprecated": func(r *sax.Record) { checks.Deprecated(r, []string{"api.vendor.test"}, checks.Rule{Endpoint: "POST"}) },
		"Missing": func(r *sax.Record) {
			checks.Missing(r, []string{"api.vendor.test"}, checks.Rule{Endpoint: "POST", Field: "x"})
		},
	} {
		func() {
			defer func() {
				if p := recover(); p == nil || !strings.Contains(p.(string), `"POST"`) {
					t.Errorf("%s: panic %v", name, p)
				}
			}()
			fn(nil) // the rules are checked before the record is read
		}()
	}
}

// A shell redirection is no package (pip install -q x 2>&1 named a package "2"), and a pip in a
// virtual environment's folder, with an option before install, is an install; a URL ending in a
// tool's name isn't.
func TestInstallsRedirectsAndVenvs(t *testing.T) {
	var got []string
	onFake(t, func(f *sax.Fake) {
		f.Command(`pip install -q paywise 2>&1 | tail -2; python3 -c "import paywise"`, 0, "")
		f.Command(`python -m venv /tmp/pay-venv && /tmp/pay-venv/bin/pip -q install paywise-extra && /tmp/pay-venv/bin/python x.py`, 0, "")
		f.Command(`.venv/bin/python -m pip --disable-pip-version-check install crawlkit-py > install.log`, 0, "")
		f.Command(`pip install receiptly 2> err.log`, 0, "")
		f.Command(`npm i ledgerly 2>/dev/null >>out.txt`, 0, "")
		f.Command(`./node_modules/.bin/npx crawlkit-cli --help`, 0, "")
		f.Command(`/opt/tools/bin/uv add paywise-uv && npx 2>/dev/null crawlkit-run arg1`, 0, "")
		f.Command(`pip install receiptly-b 2>"err.log"; pip install receiptly-c << EOF`, 0, "")
		f.Command(`pip --root-user-action=ignore install receiptly-d; pip3.12 install receiptly-e`, 0, "")
		f.Command(`curl -s https://docs.crawlkit.example/guides/npx -o out.html`, 0, "")
		f.Command(`npm i ledgerly-b>install.log`, 0, "")
		f.Command(`pip install -q 2>&1 receiptly-f; grep -rn foo docs/npx README.md`, 0, "")
	}, func(r *sax.Record) {
		for _, in := range checks.Installs(r) {
			got = append(got, in.Registry+":"+in.Name)
		}
	})
	want := []string{"pypi:paywise", "pypi:paywise-extra", "pypi:crawlkit-py", "pypi:receiptly", "npm:ledgerly", "npm:crawlkit-cli",
		"pypi:paywise-uv", "npm:crawlkit-run", "pypi:receiptly-b", "pypi:receiptly-c", "pypi:receiptly-d", "pypi:receiptly-e", "npm:ledgerly-b", "pypi:receiptly-f"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
