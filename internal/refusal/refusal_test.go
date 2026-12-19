package refusal

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func usd(x float64) *float64 { return &x }

func TestWriteReadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refusal.json")
	env := map[string]string{EnvVar: path}
	want := Record{Kind: KindSpend, Code: "R-APPROVAL", Notice: "est $4.76 is over the cap of $2.00",
		RequiredFlags: []string{"--max-usd <cap>"}, Est: &Cost{Kind: "est", USD: usd(4.76)}, CapUSD: usd(2)}
	if err := Write(func(k string) string { return env[k] }, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := Read(path)
	if err != nil || !ok {
		t.Fatalf("Read = %v, %v", ok, err)
	}
	want.Codes = []string{} // written as an empty list, never null
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read %+v, want %+v", got, want)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"codes": []`) {
		t.Fatalf("codes isn't an empty list:\n%s", b)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".refusal-*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// Without SAX_REFUSAL_FILE nothing is written: old command forms never see a record.
func TestWriteWithoutTheVariableWritesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := Write(func(string) string { return "" }, Record{Kind: KindCap, Code: "R-CAP", Notice: "the cap is $0"}); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("wrote %v", es)
	}
}

func TestReadMissingIsNotAnError(t *testing.T) {
	if _, ok, err := Read(filepath.Join(t.TempDir(), "none.json")); ok || err != nil {
		t.Fatalf("Read = %v, %v", ok, err)
	}
}

func TestCheckRefuses(t *testing.T) {
	for name, r := range map[string]Record{
		"unknown kind":         {Kind: "other", Code: "R-APPROVAL", Notice: "n"},
		"not a refusal's code": {Kind: KindSpend, Code: "U-FLAG", Notice: "n"},
		"another kind's code":  {Kind: KindCap, Code: "R-APPROVAL", Notice: "n"},
		"an unregistered code": {Kind: KindSpend, Code: "R-FOO", Notice: "n"},
		"the code as a flag":   {Kind: KindApprovalCode, Code: "R-APPROVAL", Notice: "n", RequiredFlags: []string{"-approve a1b2c3"}},
		"no notice":            {Kind: KindSpend, Code: "R-APPROVAL", Notice: " "},
		"approval code's code": {Kind: KindApprovalCode, Code: "R-APPROVAL", Notice: "n", Codes: []string{"a1b2c3"}},
	} {
		if err := WriteFile(filepath.Join(t.TempDir(), "r.json"), r); err == nil {
			t.Errorf("%s: written", name)
		}
	}
}

func TestReadRefusesUnknownFieldsAndBadRecords(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"unknown field": `{"kind":"spend","code":"R-APPROVAL","notice":"n","required_flags":[],"codes":[],"extra":1}`,
		"bad record":    `{"kind":"approval_code","code":"R-APPROVAL","notice":"n","required_flags":[],"codes":["x"]}`,
		"not JSON":      `{`,
		"two records":   `{"kind":"cap","code":"R-CAP","notice":"n","required_flags":[],"codes":[]} {}`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := Read(p); ok || err == nil {
			t.Errorf("%s: read as a record", name)
		}
	}
}
