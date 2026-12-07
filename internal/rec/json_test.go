package rec

import (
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
	for _, x := range []any{&Record{}} {
		n := 0
		fill(t, reflect.ValueOf(x).Elem(), &n)
		if r, ok := x.(*Record); ok {
			r.SchemaVersion = schemaVersion // written as the current version, whatever it held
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
