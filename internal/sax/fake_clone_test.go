package sax

import (
	"reflect"
	"testing"
)

// clone must copy every slice and map of the fake's record, or trying one side of an Or would
// leave events in the other: a new field in rec.Record has to be added to Fake.clone.
func TestFakeCloneCopiesEveryRecordField(t *testing.T) {
	f := newFake("")
	rv := reflect.ValueOf(&f.r).Elem()
	// Give every slice and map one element, so a shared backing array would show.
	for i := 0; i < rv.NumField(); i++ {
		fv := rv.Field(i)
		if !fv.CanSet() {
			continue
		}
		switch fv.Kind() {
		case reflect.Slice:
			fv.Set(reflect.Append(reflect.MakeSlice(fv.Type(), 0, 4), reflect.New(fv.Type().Elem()).Elem()))
		case reflect.Map:
			m := reflect.MakeMap(fv.Type())
			m.SetMapIndex(reflect.New(fv.Type().Key()).Elem(), reflect.New(fv.Type().Elem()).Elem())
			fv.Set(m)
		}
	}
	c := f.clone()
	cv := reflect.ValueOf(&c.r).Elem()
	for i := 0; i < rv.NumField(); i++ {
		a, b := rv.Field(i), cv.Field(i)
		switch a.Kind() {
		case reflect.Slice, reflect.Map:
			if a.Pointer() == b.Pointer() {
				t.Errorf("Fake.clone shares rec.Record.%s: copy it in clone", rv.Type().Field(i).Name)
			}
		}
	}
}

// clone copies Keyless (a pointer, which the reflection test above doesn't cover) and the Ask
// turns, so a Keyless or Ask on one side of an Or stays on that side.
func TestFakeCloneCopiesKeylessAndAsks(t *testing.T) {
	f := newFake("")
	f.Keyless(Credential{Name: "a"})
	f.Ask("start", "asked")
	c := f.clone()
	c.Keyless(Credential{Name: "b"})
	c.Ask("more", "asked again")
	if got := f.r.Keyless.Credentials; len(got) != 1 || got[0] != "a" {
		t.Errorf("original Keyless.Credentials = %v after the clone's Keyless, want [a]", got)
	}
	if f.asks["more"] {
		t.Error("the clone's Ask turn shows in the original")
	}
	if !c.asks["start"] || c.r.Keyless == f.r.Keyless {
		t.Error("clone lost the Ask turn or shares Keyless")
	}
}
