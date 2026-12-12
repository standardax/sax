package rec

import (
	"fmt"
	"strings"
)

// UnrecognizedSecret is a value in a secret slot of a response from the vendor's API that looked random and matched
// no known secret format, nor a not_secrets entry: where it was, and its length and classes of character, never the
// value or any part of it. It is a fact the run reports (Warning), not a failure: the value is redacted only at that
// slot, so an echo of it elsewhere is kept as it is until its shape is registered.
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

// Warning is the finding as the run reports it: its place, length and classes of character, and what clears it.
// "field `token` on api.example.test held an unregistered secret-looking value (193 characters: letters, digits):
// register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret".
func (u UnrecognizedSecret) Warning() string {
	var b strings.Builder
	switch u.Where {
	case "":
		b.WriteString("slot")
	case "query":
		b.WriteString("query parameter")
	default:
		b.WriteString(u.Where)
	}
	b.WriteString(" `" + u.Name + "`")
	if u.Host != "" {
		b.WriteString(" on " + u.Host)
	}
	fmt.Fprintf(&b, " held an unregistered secret-looking value (%d characters", u.Length)
	if u.Classes != "" {
		b.WriteString(": " + u.Classes)
	}
	b.WriteString("): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret")
	return b.String()
}
