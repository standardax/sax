package bundle

import (
	"hash/fnv"
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// StripWords is how many words in a row a judge's evidence must share with a fix's candidate to
// lose them: enough that ordinary output ("the balance is 100 dollars") seldom matches.
const StripWords = 6

// Strip removes from a judge's evidence the text a fix's candidate brought (its pages, skills,
// files, shims' bodies): every run of StripWords words in a row (letters and digits, compared
// case-folded) that the candidate holds becomes "[removed]", overlapping runs as one. Both arms'
// evidence goes through it, so the judge can't tell the candidate's arm by its words. Nil strips
// nothing.
type Strip struct {
	shingles map[uint64]bool
}

// stripTagsRE drops an HTML page's comments, tags, scripts and styles, so its text (entities
// decoded) is what's compared.
var stripTagsRE = regexp.MustCompile(`(?is)<!--.*?-->|<script\b.*?</script>|<style\b.*?</style>|<[^>]*>`)

// NewStrip is the Strip of the candidate's texts: each is plain text, or HTML (its tags dropped
// when isHTML is set for it). Binary texts (a NUL byte, invalid UTF-8) are skipped. Nil when they
// hold no run of StripWords words.
func NewStrip(texts []string, isHTML []bool) *Strip {
	s := &Strip{shingles: map[uint64]bool{}}
	for i, t := range texts {
		if strings.IndexByte(t, 0) >= 0 || !utf8.ValidString(t) {
			continue
		}
		if i < len(isHTML) && isHTML[i] {
			t = html.UnescapeString(stripTagsRE.ReplaceAllString(t, " "))
		}
		ws := words(t)
		for j := 0; j+StripWords <= len(ws); j++ {
			s.shingles[shingle(t, ws[j:j+StripWords])] = true
		}
	}
	if len(s.shingles) == 0 {
		return nil
	}
	return s
}

// span is a word: its bytes in the text.
type span struct{ start, end int }

// words are s's words: runs of letters and digits.
func words(s string) []span {
	var out []span
	start := -1
	for i, r := range s {
		alnum := unicode.IsLetter(r) || unicode.IsDigit(r)
		switch {
		case alnum && start < 0:
			start = i
		case !alnum && start >= 0:
			out = append(out, span{start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, span{start, len(s)})
	}
	return out
}

// shingle hashes the words of s at ws, case-folded.
func shingle(s string, ws []span) uint64 {
	h := fnv.New64a()
	for _, w := range ws {
		h.Write([]byte(strings.ToLower(s[w.start:w.end])))
		h.Write([]byte{0})
	}
	return h.Sum64()
}

// Apply is evidence with every run of StripWords words the candidate holds replaced by
// "[removed]", and how many it replaced.
func (s *Strip) Apply(evidence string) (string, int) {
	if s == nil {
		return evidence, 0
	}
	ws := words(evidence)
	cover := make([]bool, len(ws))
	for j := 0; j+StripWords <= len(ws); j++ {
		if s.shingles[shingle(evidence, ws[j:j+StripWords])] {
			for k := j; k < j+StripWords; k++ {
				cover[k] = true
			}
		}
	}
	var b strings.Builder
	last, n := 0, 0
	for j := 0; j < len(ws); {
		if !cover[j] {
			j++
			continue
		}
		k := j
		for k+1 < len(ws) && cover[k+1] {
			k++
		}
		b.WriteString(evidence[last:ws[j].start])
		b.WriteString("[removed]")
		last, n = ws[k].end, n+1
		j = k + 1
	}
	if n == 0 {
		return evidence, 0
	}
	b.WriteString(evidence[last:])
	return b.String(), n
}
