package detect

import (
	"math"
	"strings"
	"unicode"
)

// The randomness test's thresholds (Random).
const (
	// RandomMinLen is the shortest value that can look random.
	RandomMinLen = 16
	// RandomNoDigitLen is the shortest value that looks random without both a letter and a digit.
	RandomNoDigitLen = 24
	// RandomMinEntropy is the least Shannon entropy, in bits per byte, of a value that looks random.
	RandomMinEntropy = 3.0
	// MaskRun is the length of a run of "*" or "•" that marks a value as masked, never random.
	MaskRun = 3
)

// Random reports whether v looks like a random secret: RandomMinLen bytes or more, no whitespace, a letter and a
// digit (or RandomNoDigitLen bytes or more), at least RandomMinEntropy bits per byte, and no masking run. Random
// base62 or hex values of 16 characters or more score 3.6 to 4.0 bits per byte.
func Random(v string) bool {
	if len(v) < RandomMinLen {
		return false
	}
	letter, digit := false, false
	run := 0
	for _, r := range v {
		if unicode.IsSpace(r) {
			return false
		}
		if r == '*' || r == '•' {
			if run++; run >= MaskRun {
				return false
			}
		} else {
			run = 0
		}
		letter = letter || unicode.IsLetter(r)
		digit = digit || unicode.IsDigit(r)
	}
	if !(letter && digit) && len(v) < RandomNoDigitLen {
		return false
	}
	return Entropy(v) >= RandomMinEntropy
}

// Entropy is v's Shannon entropy in bits per byte.
func Entropy(v string) float64 {
	if v == "" {
		return 0
	}
	var n [256]int
	for i := 0; i < len(v); i++ {
		n[v[i]]++
	}
	e := 0.0
	for _, c := range n {
		if c > 0 {
			p := float64(c) / float64(len(v))
			e -= p * math.Log2(p)
		}
	}
	return e
}

// Classes names the classes of character v holds, from a fixed list ("letters", "digits", "_", "-",
// "punctuation", "other"), so a finding's message never echoes a byte of the value.
func Classes(v string) string {
	var has [6]bool
	for _, r := range v {
		switch {
		case r < 128 && unicode.IsLetter(r):
			has[0] = true
		case r < 128 && unicode.IsDigit(r):
			has[1] = true
		case r == '_':
			has[2] = true
		case r == '-':
			has[3] = true
		case r < 128 && unicode.IsPunct(r) || r < 128 && unicode.IsSymbol(r):
			has[4] = true
		default:
			has[5] = true
		}
	}
	var out []string
	for i, name := range []string{"letters", "digits", "_", "-", "punctuation", "other"} {
		if has[i] {
			out = append(out, name)
		}
	}
	return strings.Join(out, ", ")
}
