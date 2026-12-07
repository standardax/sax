package results

import (
	"reflect"
	"testing"
)

// named are the struct types package results gives a name to.
var named = []reflect.Type{
	reflect.TypeFor[Record](), reflect.TypeFor[Harness](), reflect.TypeFor[Turn](), reflect.TypeFor[Usage](),
	reflect.TypeFor[Event](), reflect.TypeFor[Request](), reflect.TypeFor[Frame](), reflect.TypeFor[Unswapped](), reflect.TypeFor[ToolCall](),
	reflect.TypeFor[Command](), reflect.TypeFor[Edit](), reflect.TypeFor[Fetch](), reflect.TypeFor[Search](),
	reflect.TypeFor[SearchHit](), reflect.TypeFor[Skill](), reflect.TypeFor[Read](), reflect.TypeFor[RejectedCall](),
	reflect.TypeFor[Narration](), reflect.TypeFor[Email](), reflect.TypeFor[Attachment](),
	reflect.TypeFor[PersonAction](), reflect.TypeFor[Handover](),
	reflect.TypeFor[GradeResult](), reflect.TypeFor[Check](), reflect.TypeFor[SuiteRev](), reflect.TypeFor[Candidate](),
	reflect.TypeFor[Keyless](), reflect.TypeFor[RegistryCheck](),
	reflect.TypeFor[Verdict](), reflect.TypeFor[Assertion](), reflect.TypeFor[JudgeRun](), reflect.TypeFor[Sample](),
	reflect.TypeFor[VerdictEvent](), reflect.TypeFor[Metric](),
	reflect.TypeFor[Selection](), reflect.TypeFor[SelCase](), reflect.TypeFor[SelSkip](), reflect.TypeFor[SelError](),
	reflect.TypeFor[SelStop](),
	reflect.TypeFor[Classification](), reflect.TypeFor[NamedProduct](), reflect.TypeFor[PickJudgment](), reflect.TypeFor[Tokens](),
	reflect.TypeFor[NamedJudgment](), reflect.TypeFor[JudgeUsage](),
	reflect.TypeFor[RunLine](), reflect.TypeFor[RunAssertion](),
}

// Every struct type a file's fields reach has a name in package results, so a program reading
// run folders can name what it holds (a helper taking a []results.NamedProduct, say).
func TestEveryReachableTypeIsNamed(t *testing.T) {
	have := map[reflect.Type]bool{}
	for _, n := range named {
		have[n] = true
	}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(ty reflect.Type, path string) {
		for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice || ty.Kind() == reflect.Array || ty.Kind() == reflect.Map {
			ty = ty.Elem()
		}
		if ty.Kind() != reflect.Struct || ty.PkgPath() == "time" || seen[ty] {
			return
		}
		seen[ty] = true
		if !have[ty] {
			t.Errorf("%s (%s) has no name in package results", ty, path)
		}
		for i := range ty.NumField() {
			f := ty.Field(i)
			if f.IsExported() {
				walk(f.Type, path+"."+f.Name)
			}
		}
	}
	for _, root := range []reflect.Type{reflect.TypeFor[Record](), reflect.TypeFor[Verdict](), reflect.TypeFor[Selection](),
		reflect.TypeFor[Classification](), reflect.TypeFor[RunLine]()} {
		walk(root, root.Name())
	}
}
