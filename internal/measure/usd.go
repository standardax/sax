package measure

import (
	"reflect"
	"strings"

	"github.com/standardax/sax/internal/rec"
)

// roundUSD rounds, in place, every dollar amount in v (a pointer) to the micro-dollar (rec.USD), as
// every dollar sax writes is. A dollar field says so: its JSON name ends in _usd (cost_usd,
// per_run_usd), or it's tagged sax:"usd" (expected_usd_no_difference; the cost's per_run
// statistics: every float under it). Structs, pointers, slices and arrays are walked; nothing else
// is rounded.
func roundUSD(v any) { roundValue(reflect.ValueOf(v), false) }

func roundValue(v reflect.Value, dollars bool) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			roundValue(v.Elem(), dollars)
		}
	case reflect.Struct:
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			roundValue(v.Field(i), dollars || strings.HasSuffix(name, "_usd") || f.Tag.Get("sax") == "usd")
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			roundValue(v.Index(i), dollars)
		}
	case reflect.Map:
		// Map values aren't addressable: a dollar map (vendor spend by case) is rounded whole.
		if dollars && v.Type().Elem().Kind() == reflect.Float64 {
			for _, k := range v.MapKeys() {
				v.SetMapIndex(k, reflect.ValueOf(rec.USD(v.MapIndex(k).Float())).Convert(v.Type().Elem()))
			}
		}
	case reflect.Float64:
		if dollars && v.CanSet() {
			v.SetFloat(rec.USD(v.Float()))
		}
	}
}

// withUSDRounded is v, or a copy of it when v isn't a pointer, with its dollars rounded (roundUSD).
// The copy is shallow: slices it shares with v are rounded in v too, which only drops float noise.
func withUSDRounded(v any) any {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v
	}
	if rv.Kind() != reflect.Pointer {
		p := reflect.New(rv.Type())
		p.Elem().Set(rv)
		rv = p
	}
	roundUSD(rv.Interface())
	return rv.Interface()
}
