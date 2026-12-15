package verdict

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fill sets every exported field reachable from v to a value that isn't the zero one (so
// omitempty never hides a field), numbering them so no two are alike.
func fill(t *testing.T, v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString("s" + strconv.Itoa(*n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(int64(*n))
	case reflect.Uint8:
		v.SetUint(uint64(*n % 256))
	case reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := 0; i < 2; i++ {
			fill(t, s.Index(i), n)
		}
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(t, k, n)
		fill(t, e, n)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(t, p.Elem(), n)
		v.Set(p)
	case reflect.Interface:
		v.Set(reflect.ValueOf("v" + strconv.Itoa(*n))) // JSON reads a string back as a string
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 3, 10, 0, *n%60, 0, time.UTC)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() || strings.Split(f.Tag.Get("json"), ",")[0] == "-" {
				continue
			}
			fill(t, v.Field(i), n)
		}
	default:
		t.Fatalf("fill: a %s (%s): teach the round-trip test this kind", v.Kind(), v.Type())
	}
}

// Every field of the saved file's types survives a JSON round trip: a field that can't (an
// unexported type, a custom marshaler that loses data, a duplicated JSON name) fails here.
func TestJSONRoundTrip(t *testing.T) {
	for _, x := range []any{&Run{}} {
		n := 0
		fill(t, reflect.ValueOf(x).Elem(), &n)
		// What MarshalJSON derives (the version, each assertion's ID and Outcome) is written as it
		// derives it, whatever the fields held.
		r := x.(*Run)
		r.SchemaVersion = SchemaVersion
		for i, a := range r.Assertions {
			r.Assertions[i].ID, r.Assertions[i].Outcome = AssertionID(a), AssertionOutcome(a)
		}
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		back := reflect.New(reflect.TypeOf(x).Elem()).Interface()
		if err := json.Unmarshal(b, back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(x, back) {
			b2, _ := json.Marshal(back)
			t.Fatalf("%T doesn't survive a JSON round trip:\n%s\n%s", x, b, b2)
		}
	}
}

// verdict.json carries each assertion's ID and Outcome and the current version, without changing
// the Run marshaled; passed only where a writer set it.
func TestVerdictDerivedFields(t *testing.T) {
	r := Run{SchemaVersion: 1, Assertions: []Assertion{
		{Kind: "require", Description: "a", Applied: true, Pass: true},
		{Kind: "never", Description: "b", Applied: true, Pass: false, Group: []string{"g"}},
		{Kind: "require", Description: "c", Applied: false, Pass: true},
		{Kind: "require", Description: "d", Applied: true, Undecided: true},
	}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if r.Assertions[0].ID != "" || r.SchemaVersion != 1 {
		t.Error("marshaling changed the Run")
	}
	var back Run
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	want := []string{OutcomePass, OutcomeFail, OutcomeNotApplied, OutcomeUndecided}
	for i, a := range back.Assertions {
		if a.Outcome != want[i] || a.ID != AssertionID(r.Assertions[i]) || len(a.ID) != 12 {
			t.Errorf("assertion %d: id %q outcome %q", i, a.ID, a.Outcome)
		}
	}
	if back.SchemaVersion != SchemaVersion || back.RunPassed != nil {
		t.Errorf("version %d, passed %v", back.SchemaVersion, back.RunPassed)
	}
	f := false
	r.RunPassed = &f
	if b, _ := json.Marshal(r); !bytes.Contains(b, []byte(`"passed":false`)) {
		t.Errorf("a failed run's verdict lacks passed: %s", b)
	}
}

// This sax reads its own version and 4 (whose verdicts settle by the old rule): an older file was
// written by a build from before sax's first release, and a newer one by a later sax; both are
// refused rather than misread.
func TestCheckFileVersions(t *testing.T) {
	if SchemaVersion != 5 {
		t.Fatalf("SchemaVersion %d, want 5", SchemaVersion)
	}
	for v, ok := range map[int]bool{0: false, 1: false, 2: false, 3: false, 4: true, 5: true, 6: false} {
		b := []byte(`{"schema_version":` + strconv.Itoa(v) + `}`)
		err := CheckFile("verdict.json", b)
		if (err == nil) != ok {
			t.Errorf("version %d: %v", v, err)
		}
		if v < MinReadVersion && (err == nil || !strings.Contains(err.Error(), "before sax's first release")) {
			t.Errorf("version %d: %v, want the pre-release refusal", v, err)
		}
	}
	if err := CheckFile("verdict.json", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "before sax's first release") {
		t.Errorf("no schema_version: %v", err)
	}
	b, _ := json.Marshal(Run{SchemaVersion: 3})
	if !strings.Contains(string(b), `"schema_version":5`) {
		t.Errorf("a verdict read in version 3 is written as %s", b)
	}
}
