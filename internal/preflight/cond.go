package preflight

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/query"
)

// Ops are the operators a Cond may have.
var Ops = []string{"eq", "gt", "gte", "lt", "lte", "present", "absent", "contains"}

// CheckCond reports what's wrong with a condition, or nil: a path internal/query reads, a known
// operator, and a value its operator takes (a number for gt, gte, lt and lte; text for contains;
// none for present and absent; a JSON scalar for eq).
func CheckCond(c Cond) error {
	if strings.TrimSpace(c.Path) == "" {
		return fmt.Errorf("a condition needs a path")
	}
	switch c.Op {
	case "present", "absent":
		if c.Value != nil && c.Value != true {
			return fmt.Errorf("%s takes true", c.Op)
		}
	case "gt", "gte", "lt", "lte":
		if _, ok := c.Value.(float64); !ok {
			return fmt.Errorf("%s takes a number", c.Op)
		}
	case "contains":
		if _, ok := c.Value.(string); !ok {
			return fmt.Errorf("contains takes text")
		}
	case "eq":
		switch c.Value.(type) {
		case string, float64, bool, nil:
		default:
			return fmt.Errorf("eq takes text, a number, true, false or null")
		}
	default:
		return fmt.Errorf("unknown operator %q: one of %s", c.Op, strings.Join(Ops, ", "))
	}
	return nil
}

// Holds reports whether c holds on doc (a decoded JSON body), and the value it read (the first
// at its path, nil when there's none), for the failure's wording. A path with * or a selection
// reads every value there: present holds when there's at least one, absent when there's none,
// and the comparisons when any value meets them.
func Holds(c Cond, doc any) (bool, any) {
	vals, _ := query.Get(doc, c.Path)
	var first any
	if len(vals) > 0 {
		first = vals[0]
	}
	switch c.Op {
	case "present":
		for _, v := range vals {
			if query.IsPresent(v) {
				return true, v
			}
		}
		return false, first
	case "absent":
		for _, v := range vals {
			if query.IsPresent(v) {
				return false, v
			}
		}
		return true, first
	}
	for _, v := range vals {
		if holdsOne(c, v) {
			return true, v
		}
	}
	return false, first
}

func holdsOne(c Cond, v any) bool {
	switch c.Op {
	case "eq":
		return query.Equal(v, c.Value)
	case "contains":
		got, ok := query.Text(v)
		want, _ := c.Value.(string)
		return ok && strings.Contains(got, want)
	}
	got, ok := query.Num(v)
	want, _ := c.Value.(float64)
	if !ok {
		return false
	}
	switch c.Op {
	case "gt":
		return got > want
	case "gte":
		return got >= want
	case "lt":
		return got < want
	case "lte":
		return got <= want
	}
	return false
}

// describe says why c failed, quoting the value read only when it's a number, true, false or
// null (a vendor's text could hold anything).
func describe(c Cond, got any) string {
	var seen string
	switch v := got.(type) {
	case nil:
		seen = "there's no value"
	case float64:
		seen = "it's " + strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		seen = "it's " + strconv.FormatBool(v)
	default:
		seen = "it holds something else"
	}
	want := map[string]string{"gt": "above", "gte": "at least", "lt": "below", "lte": "at most"}
	switch c.Op {
	case "present":
		return fmt.Sprintf("%s isn't there", c.Path)
	case "absent":
		return fmt.Sprintf("%s is there, and shouldn't be", c.Path)
	case "contains":
		return fmt.Sprintf("%s doesn't contain the text wanted (%s)", c.Path, seen)
	case "eq":
		return fmt.Sprintf("%s isn't %v (%s)", c.Path, shown(c.Value), seen)
	}
	return fmt.Sprintf("%s should be %s %v (%s)", c.Path, want[c.Op], shown(c.Value), seen)
}

func shown(v any) any {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	if v == nil {
		return "null"
	}
	return v
}
