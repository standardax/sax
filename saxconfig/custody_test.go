package saxconfig

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/rec"
)

// TestImportTextScrubOverlaps: spans of several formats, overlapping or in any order, never leave a
// secret in a committed sample's text (they're sorted and merged before splicing).
func TestImportTextScrubOverlaps(t *testing.T) {
	gh := "gh" + "p_" + "Ex4mple0example1EXAMPLE2example3EXAM"
	pg := "PGPASS" + "WORD=" + "hunter2hunter2hunter2"
	uri := "postgres://admin:" + "S3cretPassw0rdXYZ" + "@db.example/x"
	sc := textScrub(&rec.Record{}, nil)
	for _, in := range []string{gh + " then " + pg, pg + " then " + gh, uri + " " + gh, gh + " " + uri, pg + " " + uri, uri + " " + pg} {
		out := sc(in)
		for _, secret := range []string{"Ex4mple0", "hunter2", "S3cretPassw0rd"} {
			if strings.Contains(out, secret) {
				t.Errorf("%q survived: %q", secret, out)
			}
		}
	}
}

// TestImportVarsScrubbedAtDepth: a var's nested strings go through the text scrub, and a nested
// member named like a credential is redacted, without changing the record's own vars.
func TestImportVarsScrubbedAtDepth(t *testing.T) {
	gh := "gh" + "p_" + "Ex4mple0example1EXAMPLE2example3EXAM"
	r := &rec.Record{Vars: map[string]any{"cfg": map[string]any{"note": "token " + gh, "password": "plainpassword123", "list": []any{gh}}}}
	var out imported
	importEvents(&out, r, importScrub{}, map[int]int{})
	got := out.Vars["cfg"].(map[string]any)
	if got["password"] != "<redacted>" || strings.Contains(got["note"].(string), "Ex4mple0") || strings.Contains(got["list"].([]any)[0].(string), "Ex4mple0") {
		t.Errorf("nested vars: %v", got)
	}
	if r.Vars["cfg"].(map[string]any)["password"] != "plainpassword123" {
		t.Error("the record's own vars changed")
	}
}

// TestSaveRefusesWildcardSecret: a * over an object takes member names the path doesn't spell; a
// value in a secret's place is never saved into state or lists (visible to the agent), and a value
// matching the config's own secret_formats isn't either.
func TestSaveRefusesWildcardSecret(t *testing.T) {
	withLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"result": {"access_token": "Zq81mWk3Tn5vRb7XcY2pLd9S", "name": "acct-1"}, "other": {"name": "acct-2"}, "ref": "acmeref_0123456789abcdef", "sess": "0123456789abcdef01234567"}`)
	}))
	defer srv.Close()
	for p, want := range map[string]string{"result.*": "a secret's place", "other.*": "", "ref": "looks like a secret", "sess": "looks like a secret"} {
		c, err := steps(t, srv.URL, `[{"name": "a", "credential": "token", "method": "GET", "url": "`+srv.URL+`/x", "save": [{"state_list": "ids", "path": "`+p+`", "type": "text"}]}]`)
		if err != nil {
			t.Fatalf("%s: load: %v", p, err)
		}
		if p == "ref" || p == "sess" {
			// The same config with a secret format for the value: one anywhere, and one scoped to a
			// header with no fixed prefix (a saved value sits in no slot, so it still counts).
			src := strings.Replace(stepsSrc(srv.URL, `[{"name": "a", "credential": "token", "method": "GET", "url": "`+srv.URL+`/x", "save": [{"state_list": "ids", "path": "`+p+`", "type": "text"}]}]`),
				`"credentials":`, `"secret_formats": [{"name": "acme-ref", "pattern": "acmeref_[a-f0-9]{16}", "example": "acmeref_0000000000000000"},
				{"name": "acme-session", "pattern": "[a-f0-9]{24}", "in": ["header:X-Acme-Session"], "example": "abcdefabcdefabcdefabcdef"}], "credentials":`, 1)
			if c, err = Parse([]byte(src), "/suite/vendor.json", nil); err != nil {
				t.Fatal(err)
			}
		}
		fs, err := run(t, c)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", p, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: got %v, want %q", p, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "access_token") {
			t.Errorf("%s: the error quotes the response's member name: %v", p, err)
		}
		for _, v := range fs.lists["ids"] {
			if v == "Zq81mWk3Tn5vRb7XcY2pLd9S" || strings.HasPrefix(v, "acmeref_") || v == "0123456789abcdef01234567" {
				t.Errorf("%s: a secret was saved: %v", p, fs.lists)
			}
		}
	}
}

// TestRunObjectsWildcardSecretID: a run object's id path with a * never takes a secret's place
// for an ID (it would go in a DELETE URL and the step log).
func TestRunObjectsWildcardSecretID(t *testing.T) {
	withLoopback(t)
	api := &notesAPI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	src := strings.Replace(notesConfig(srv.URL, "", "", ""), `"id": "id", "id_shape"`, `"id": "*", "id_shape"`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := "https://" + host + "/v1/notes"
	r := recordOf(t, c, func(f *sax.Fake) {
		f.Request("POST", u, 201, `{"title": "a"}`).Response(`{"id": "note_A1", "secret_token": "note_SECRETVALUE9"}`)
	})
	ls := &loggingSetup{fakeSetup: newFakeSetup()}
	if err := runSteps(ls, nil, r, c.cleanupOf(t, "use/x"), true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(api.deleted, []string{"note_A1"}) {
		t.Errorf("deleted %v", api.deleted)
	}
	for _, l := range objectLines(ls) {
		if strings.Contains(l, "note_SECRETVALUE9") {
			t.Errorf("the log holds the secret: %s", l)
		}
	}
}
