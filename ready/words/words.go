// Package words is how a keyless use attempt's readiness up to auth is said to people: the stage
// line, each attempt's words and what a keyless run leaves untested. sax's text output and the
// hosted report share it, so both say the same thing. It imports nothing of sax.
//
// Getting to the key is never a pass: none of these words says passed, works or ready.
package words

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// StagePrefix opens the stage line.
const StagePrefix = "Use, without a key: "

// RowLabel is the stage table's label for the readiness sub-row under use.
const RowLabel = "without a key"

// GotToKey is an attempt that did everything it could before the key.
const GotToKey = "Got to the key"

// StuckBeforeKey is an attempt that got stuck before the key.
const StuckBeforeKey = "Stuck before the key"

// CantTell is an attempt whose readiness couldn't be decided.
const CantTell = "Can't tell"

// NotTestedWhat is what a keyless run leaves untested.
const NotTestedWhat = "Whether the calls work"

// NotTestedWhy is why NotTestedWhat wasn't tested.
const NotTestedWhy = "agents had no working key. A test key would check this."

// Counts is the stage line without its prefix: "N of M agent runs did everything up to the key. K got
// stuck before it. J couldn't be told.", M being ready + notReady + unknown.
func Counts(ready, notReady, unknown int) string {
	return fmt.Sprintf("%d of %d agent runs did everything up to the key. %d got stuck before it. %d couldn't be told.",
		ready, ready+notReady+unknown, notReady, unknown)
}

// StageLine is the whole stage line: StagePrefix and Counts.
func StageLine(ready, notReady, unknown int) string {
	return StagePrefix + Counts(ready, notReady, unknown)
}

// NotTested is the not-tested line: "Whether the calls work: agents had no working key. A test key
// would check this."
func NotTested() string {
	return NotTestedWhat + ": " + NotTestedWhy
}

// CheckNames are failed readiness parts ("docs.read", "auth_wall.wall", "state") as check names,
// each once, in order: "docs", "auth wall", "state".
func CheckNames(failed []string) []string {
	var out []string
	for _, p := range failed {
		c, _, _ := strings.Cut(p, ".")
		c = strings.ReplaceAll(c, "_", " ")
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// Attempt is one attempt's readiness in words, by its result ("ready", "not_ready", "unknown"):
// GotToKey; StuckBeforeKey with its failed checks in parentheses and ": why" when given; CantTell
// with ": why" when given. Any other result reads as CantTell: nothing decided it.
func Attempt(result string, checks []string, why string) string {
	var s string
	switch result {
	case "ready":
		return GotToKey
	case "not_ready":
		s = StuckBeforeKey
		if len(checks) > 0 {
			s += " (" + strings.Join(checks, ", ") + ")"
		}
	default:
		s = CantTell
	}
	if why = TrimWhy(why); why != "" {
		s += ": " + why
	}
	return s
}

// Lower is s with its first letter lower case, for words shown mid-line ("not graded · got to the
// key").
func Lower(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// TrimWhy is a recorded readiness why without its result's own words, which the record keeps at
// its start ("not ready: ", "can't tell: "; a ready one's whole why is "ready up to auth"): the
// words above say the result.
func TrimWhy(why string) string {
	why = strings.TrimSpace(why)
	if why == "ready up to auth" {
		return ""
	}
	for _, p := range []string{"not ready: ", "can't tell: "} {
		why = strings.TrimPrefix(why, p)
	}
	return why
}
