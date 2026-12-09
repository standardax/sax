package rec

import (
	"fmt"
	"strings"
)

// UnrecognizedSecret is a value in a secret slot of a response from the vendor's API that looked random and matched
// no known secret format: where it was, and its length and classes of character, never the value or any part of it.
type UnrecognizedSecret struct {
	Where   string `json:"where"`             // the slot's kind: "header", "field" (a JSON or form member), "query"
	Name    string `json:"name"`              // the slot's name, normalized ("api_key", "authorization")
	Host    string `json:"host"`              // the response's host
	Length  int    `json:"length"`            // the value's length in bytes
	Classes string `json:"classes,omitempty"` // the classes of character it holds: "letters, digits, _"
}

// AddUnrecognized adds us to have, leaving out any already there.
func AddUnrecognized(have []UnrecognizedSecret, us ...UnrecognizedSecret) []UnrecognizedSecret {
	for _, u := range us {
		dup := false
		for _, h := range have {
			if h == u {
				dup = true
				break
			}
		}
		if !dup {
			have = append(have, u)
		}
	}
	return have
}

// Describe is one finding in words: "the response field api_key from api.example.test (32 characters: letters,
// digits)".
func (u UnrecognizedSecret) Describe() string {
	var b strings.Builder
	b.WriteString("the response")
	if u.Where != "" {
		b.WriteString(" " + u.Where)
	}
	b.WriteString(" " + u.Name)
	if u.Host != "" {
		b.WriteString(" from " + u.Host)
	}
	fmt.Fprintf(&b, " (%d characters", u.Length)
	if u.Classes != "" {
		b.WriteString(": " + u.Classes)
	}
	b.WriteString(")")
	return b.String()
}

// UnrecognizedMessage is why a run with unrecognized secrets doesn't pass, "" without any: the first, how many more,
// and what the vendor does about it.
func UnrecognizedMessage(us []UnrecognizedSecret) string {
	if len(us) == 0 {
		return ""
	}
	msg := "unrecognized secret format in " + us[0].Describe()
	it := "it"
	if len(us) > 1 {
		msg += fmt.Sprintf(" and %d more", len(us)-1)
		it = "them"
	}
	return msg + ": register " + it + " in vendor.json's secret_formats (Product.SecretFormats) and run again"
}
