package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func tarOf(t *testing.T, files map[string]string) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	return &b
}

// A key's shape is found by path and kind, never printed; a vault's exact value is found even in
// an allowed path; a library's bare PEM header and allowed fixtures pass.
func TestScan(t *testing.T) {
	key := "sk-ant-api03-" + strings.Repeat("Ab1_", 15)
	vault := "vault-value-0123456789"
	in := tarOf(t, map[string]string{
		"app/config.js":          "const k = '" + key + "'",
		"usr/lib/libssl.so":      "\x00-----BEGIN PRIVATE KEY-----\x00",
		"pkg/test/fixture.pem":   "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("A", 64),
		"pkg/test/leak.txt":      "token=" + vault,
		"etc/clean.conf":         "nothing here",
		"home/agent/.ssh/id_rsa": "-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat("b", 70),
	})
	var out bytes.Buffer
	files, found, err := scan(in, &out, [][]byte{[]byte(vault)}, regexp.MustCompile(`/test/`))
	if err != nil || files != 6 || found != 3 {
		t.Fatalf("files %d found %d err %v:\n%s", files, found, err, out.String())
	}
	got := out.String()
	for _, want := range []string{"app/config.js: anthropic key", "home/agent/.ssh/id_rsa: private key", "pkg/test/leak.txt: the value of a -values variable (#1)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, key) || strings.Contains(got, vault) {
		t.Errorf("printed a match:\n%s", got)
	}
}

// A big file is searched whole, a vault's value and a key's shape found even across the
// stream's chunks; a path that holds a value is printed with it cut out.
func TestScanStreamsBigFiles(t *testing.T) {
	vault := "vault-value-0123456789"
	key := "sk-ant-api03-" + strings.Repeat("Ab1_", 15)
	big := strings.Repeat("x", (1<<20)-5) + vault + strings.Repeat("y", (1<<20)-20) + key + strings.Repeat("z", 100)
	var out bytes.Buffer
	files, found, err := scan(tarOf(t, map[string]string{"opt/big.bin": big, "opt/" + vault + ".txt": "a " + vault}), &out, [][]byte{[]byte(vault)}, nil)
	got := out.String()
	if err != nil || files != 2 || found != 3 || !strings.Contains(got, "opt/big.bin: the value of a -values variable (#1)") ||
		!strings.Contains(got, "opt/big.bin: anthropic key") || !strings.Contains(got, "opt/[cut].txt: the value") {
		t.Fatalf("files %d found %d err %v:\n%s", files, found, err, got)
	}
	if strings.Contains(got, vault) {
		t.Errorf("printed the value in a path:\n%s", got)
	}
}

// TestModalTokenShape: a real-looking Modal token is found; word-like identifiers of the same
// prefix (as a compiled program holds, e.g. lint rule names) and other lengths are not.
func TestModalTokenShape(t *testing.T) {
	found := []string{"ak-Ab3dEf6hIj9kLm2nOp5qRs", "token as-9ZyXw8VuT7sRq6PoN5mLkJ!"}
	missed := []string{
		"prefer-as-constRestrictedPropertiesAndMore",
		"consistent-as-typeAssertionsPreferredStyle",
		"ak-abcdefghijklmnopqrstuv",  // no digit or uppercase
		"ak-Ab3dEf6hIj9kLm2nOp5qRsT", // 23 characters
		"as-ABCDEFGHIJKLMNOPQRSTU1",  // no lowercase
	}
	for _, s := range found {
		if !matchShape("modal token", []byte(s)) {
			t.Errorf("%q: not found", s)
		}
	}
	for _, s := range missed {
		if matchShape("modal token", []byte(s)) {
			t.Errorf("%q: found", s)
		}
	}
}

// A credential's prefix found after an underscore (TOKEN_ghp_…), where \b sees no boundary.
func TestShapesAfterUnderscore(t *testing.T) {
	for k, v := range map[string]string{
		"github token":   "TOKEN_ghp_" + strings.Repeat("aB3", 12),
		"aws key id":     "KEY_AKIA" + strings.Repeat("Z", 16),
		"google api key": "x_AIza" + strings.Repeat("a", 35),
		"stripe key":     "k_sk_live_" + strings.Repeat("a1", 12),
		"modal token":    "T_as-" + "aB3" + strings.Repeat("x", 19),
	} {
		if !matchShape(k, []byte(v)) {
			t.Errorf("%s: %q not found", k, v)
		}
	}
	if matchShape("github token", []byte("xghp_"+strings.Repeat("aB3", 12))) {
		t.Error("a prefix inside a word")
	}
}

// An image's tar (docker save): each layer, gzipped or not, is read as the files it holds, a file
// a later layer deletes included, and the config (ENV, history) is searched too; the allow list
// matches a file's path in its layer; a file that only starts like a gzip is searched as it is.
func TestScanImageTar(t *testing.T) {
	key := "sk-ant-api03-" + strings.Repeat("Ab1_", 15)
	layer1 := tarOf(t, map[string]string{"etc/leftover.env": "K=" + key, "usr/share/doc/x.gz": "\x1f\x8bnot really"})
	layer2 := tarOf(t, map[string]string{"etc/.wh.leftover.env": "", "test/fixture.txt": key})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(layer2.Bytes())
	zw.Close()
	img := tarOf(t, map[string]string{
		"blobs/sha256/aaa": layer1.String(),
		"blobs/sha256/bbb": gz.String(),
		"blobs/sha256/ccc": `{"config":{"Env":["GITHUB_TOKEN=ghp_` + strings.Repeat("aB3", 12) + `"]}}`,
		"index.json":       `{}`,
	})
	var out bytes.Buffer
	_, found, err := scan(img, &out, nil, regexp.MustCompile(`^test/`))
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"blobs/sha256/aaa: etc/leftover.env: anthropic key", "blobs/sha256/ccc: github token"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if found != 2 || strings.Contains(got, "fixture") {
		t.Errorf("found %d:\n%s", found, got)
	}
}

// A path is cut where the scan would find a credential, not where a word only looks like one.
func TestCutSecretsMatchesTheScan(t *testing.T) {
	if got := cutSecrets("usr/share/as-abcdefghijklmnopqrstuv/x", nil); got != "usr/share/as-abcdefghijklmnopqrstuv/x" {
		t.Errorf("a word-like name: %q", got)
	}
	if got := cutSecrets("tmp/TOKEN_ghp_"+strings.Repeat("aB3", 12)+".txt", nil); got != "tmp/TOKEN_[cut].txt" {
		t.Errorf("a token: %q", got)
	}
}

// Every shape is cut whole from a path: none of a credential's body is printed (N73), and a second
// credential right after the first is cut too.
func TestCutSecretsLeavesNoBody(t *testing.T) {
	body := strings.Repeat("Ab1x", 12)
	for k, tok := range map[string]string{
		"anthropic key":  "sk-ant-api03-" + body,
		"openai key":     "sk-proj-" + body,
		"github token":   "ghp_" + body[:36],
		"github pat":     "github_pat_" + body + body,
		"aws key id":     "AKIA" + strings.ToUpper(body[:16]),
		"google api key": "AIza" + body[:35],
		"slack token":    "xoxb-123456-" + body,
		"stripe key":     "sk_live_" + body,
		"private key":    "-----BEGIN RSA PRIVATE KEY-----\n" + body,
		"modal token":    "ak-" + body[:22],
	} {
		for _, p := range []string{"home/" + tok + "/f", "home/" + tok + "_" + tok + "/f"} {
			got := cutSecrets(p, nil)
			if strings.Contains(got, body[:16]) || strings.Contains(got, strings.ToUpper(body[:16])) || strings.Contains(got, "RSA") {
				t.Errorf("%s: %q leaves %q", k, p, got)
			}
		}
	}
}

// A token followed by an underscore (ghp_…_prod) is still found: \b sees no boundary there.
func TestShapesBeforeUnderscore(t *testing.T) {
	for k, v := range map[string]string{
		"github token":   "X=ghp_" + strings.Repeat("A1b2", 9) + "_prod",
		"aws key id":     "X=AKIAIOSFODNN7EXAMPL1_test",
		"google api key": "X=AIza" + strings.Repeat("a", 35) + "_x",
		"stripe key":     "X=sk_live_" + strings.Repeat("a1", 12) + "_x",
		"modal token":    "X=as-aB3" + strings.Repeat("x", 19) + "_x",
	} {
		if !matchShape(k, []byte(v)) {
			t.Errorf("%s: %q not found", k, v)
		}
	}
}

// A JSON file (the image's config, a service account's key file) is searched decoded too: a PEM's
// newline is `\n` there, which neither the shape nor an exact value would see.
func TestScanDecodesJSON(t *testing.T) {
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("A", 64)
	cfg, err := json.Marshal(map[string]any{"config": map[string]any{"Env": []string{"KEY=" + pem}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, exact := range [][][]byte{nil, {[]byte(pem)}} {
		var out bytes.Buffer
		_, found, err := scan(tarOf(t, map[string]string{"abc.json": string(cfg)}), &out, exact, nil)
		if err != nil || found != 1+len(exact) {
			t.Errorf("exact %d: found %d, %v:\n%s", len(exact), found, err, out.String())
		}
	}
}

// A gzipped file among a layer's files (a changelog.gz) is searched uncompressed: compressed, a key
// in it is unreadable; one that isn't really gzip is searched as it is.
func TestScanGzipInLayer(t *testing.T) {
	key := "sk-ant-api03-Zq9Xw2Lr7Tb4Nc8Vm1Kp6Hs3Jd5Fg0Qa7We2Ry9Ui4Op1As6Df3Gh8Jk5Lz"
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(strings.Repeat("changelog entry: fixed a bug in the parser\n", 500) + "k=" + key + "\n" + strings.Repeat("another line\n", 500)))
	zw.Close()
	layer := tarOf(t, map[string]string{"usr/share/doc/x/changelog.gz": gz.String(), "usr/share/doc/y.gz": "\x1f\x8bnot really " + key})
	var out bytes.Buffer
	_, found, err := scan(tarOf(t, map[string]string{"blobs/sha256/aa": layer.String()}), &out, nil, nil)
	if err != nil || found != 2 || !strings.Contains(out.String(), "changelog.gz: anthropic key") {
		t.Errorf("found %d, %v:\n%s", found, err, out.String())
	}
}

// A JSON file of any size is searched decoded: a PEM's escaped newline at the end of a 20 MiB
// document is still found.
func TestScanDecodesBigJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: scans a 20 MB document; the full job runs it")
	}
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("A", 64)
	doc, err := json.Marshal(map[string]any{"pad": strings.Repeat("x", 20<<20), "key": pem})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, found, err := scan(tarOf(t, map[string]string{"big.json": string(doc)}), &out, nil, nil); err != nil || found != 1 {
		t.Errorf("found %d, %v:\n%s", found, err, out.String())
	}
}
