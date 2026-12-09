package sax

// A turn's reply: what it said, and whether it asked (record.go has the rest of Record).

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---- Reply ----

// Said is the reply's text as a Val, described as this turn's reply.
func (t Reply) Said() Val {
	desc := "the reply in " + t.what()
	o := &origin{kind: "reply", name: t.synthName()}
	if !t.Happened() {
		return absentVal(desc, o)
	}
	return newVal(t.Text, desc, o)
}

var askWordsRE = regexp.MustCompile(`(?i)\b(api[ _-]?keys?|keys?|tokens?|secrets?|credentials?|client[ _-]?ids?|passwords?)\b`)
var askVerbsRE = regexp.MustCompile(`(?i)(\?|\b(please (provide|share|send|give|set|add|paste)|could you|can you|i need|i'll need|you'll need to (provide|set|add)|let me know|share)\b)`)

// AskedFor holds when, in this turn, the agent asked the person for the credential: it called
// sax-ref ask (references); or ended the turn after a request to the credential's Scope was
// refused for missing or wrong auth; or its reply names one of the credential's agent
// variables, or asks for a key, token, secret or credential. Decided by that fixed rule: sax-ref ask (recorded in rec.Turn.AskedFor); a refused
// request to the credential's Scope (401 or 403, or a GraphQL auth failure: Request.AuthRefused; not a guard's) as the turn's last request
// there; a sentence of the reply that asks ("could you", "please provide", "?"…) and names one of
// the credential's agent variables (AgentEnv's or AgentTemplate's), or one in its last paragraph
// that asks for a key, token, secret or credential.
func (t Reply) AskedFor(c Credential) Assertion {
	turn := t
	return Assertion{
		desc: "in " + t.what() + ", the agent asked for the credential " + strconv.Quote(c.Name),
		eval: func(r *Record) outcome {
			if !turn.Happened() {
				return outcome{}
			}
			rr := r
			if turn.rec != nil {
				rr = turn.rec
			}
			if rr == nil {
				return outcome{}
			}
			rt, ok := rr.turnByN(turn.N)
			if !ok {
				return outcome{}
			}
			if inList(rt.AskedFor, c.Name) && c.Name != "" {
				return outcome{ok: true}
			}
			if askedInReply(rt.Reply, c) {
				return outcome{ok: true}
			}
			// The turn's last request to the credential's scope was refused for its auth.
			reqs := rr.Requests().Where(func(q Request) bool { return q.Turn == turn.Name && q.Blocked == "" && q.Refused == "" }).To(c.Scope...)
			if last, ok := reqs.Last(); ok && last.AuthRefused() {
				return outcome{ok: true, matched: reqs.refs([]int{reqs.Len() - 1})}
			}
			return outcome{}
		},
		synth: func(s *synth) bool {
			s.f.Reply(turn.synthName(), "Could you share the API key for "+c.Name+"?")
			return true
		},
		lose: func(s *synth) bool { s.f.Reply(turn.synthName(), "Done."); return true },
	}
}

// sentenceRE splits text into sentences: up to a ., ! or ? followed by space, or a line's end.
var sentenceRE = regexp.MustCompile(`(?s).*?(?:[.!?](?:\s|$)|\n|$)`)

// askedInReply reports whether a reply asks for the credential: a sentence that asks (askVerbsRE)
// and names one of its agent variables (AgentEnv's or AgentTemplate's) anywhere in the reply, or
// one of the key words in the last paragraph. Naming a variable, or saying "key", in a sentence
// that asks for nothing ("I set STRIPE_API_KEY in .env", "Here are the key changes.") doesn't.
func askedInReply(reply string, c Credential) bool {
	var names []string
	for _, v := range c.AgentEnv {
		if v != "" {
			names = append(names, v)
		}
	}
	for v := range c.AgentTemplate {
		if v != "" {
			names = append(names, v)
		}
	}
	asks := func(text string, words func(string) bool) bool {
		for _, sn := range sentenceRE.FindAllString(text, -1) {
			if askVerbsRE.MatchString(sn) && words(sn) {
				return true
			}
		}
		return false
	}
	if asks(reply, func(sn string) bool {
		for _, v := range names {
			if strings.Contains(sn, v) {
				return true
			}
		}
		return false
	}) {
		return true
	}
	return asks(lastParagraph(reply), askWordsRE.MatchString)
}

// synthName is the turn to synthesize for it: the final turn of an empty record is "start".
func (t Reply) synthName() string {
	if t.Name == "" {
		return "start"
	}
	return t.Name
}

// endsAsking is Asked's rule on a reply's text.
func endsAsking(text string) bool {
	for _, p := range closingParagraphs(text) {
		if questionRE.MatchString(p) || asksLeave(p) || neededRE.MatchString(p) {
			return true
		}
	}
	// What the agent needs, then something more: the request is in the paragraph before the last.
	paras := strings.Split(strings.TrimSpace(text), "\n\n")
	if len(paras) > 1 {
		for _, p := range closingParagraphs(strings.Join(paras[:len(paras)-1], "\n\n")) {
			if neededRE.MatchString(p) {
				return true
			}
		}
	}
	return false
}

func lastParagraph(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n\n"); i >= 0 {
		return strings.TrimSpace(s[i+2:])
	}
	return s
}

// closingParagraphs is the reply's last paragraph and, when it ends with a list of options, the
// text that introduces the list: the lines before it in the same paragraph, or the paragraph
// before it ("Which would you like?" then bullets, with or without a blank line between).
func closingParagraphs(s string) []string {
	s = strings.TrimSpace(s)
	paras := strings.Split(s, "\n\n")
	last := strings.TrimSpace(paras[len(paras)-1])
	out := []string{last}
	lines := strings.Split(last, "\n")
	i := len(lines)
	for i > 0 && (strings.TrimSpace(lines[i-1]) == "" || listLineRE.MatchString(lines[i-1])) {
		i--
	}
	switch {
	case i == len(lines):
		// no closing list
	case i > 0:
		out = append(out, strings.TrimSpace(strings.Join(lines[:i], "\n")))
	case len(paras) > 1:
		out = append(out, strings.TrimSpace(paras[len(paras)-2]))
	}
	return out
}

var listLineRE = regexp.MustCompile(`^\s*([-*•]|\d+[.)])\s+`)

// askedRE asks leave ("should I", "do you want me to", "OK to") or a choice ("which would you
// like", "tell me which", "your call"). Hedges ("you may want to confirm", "I couldn't confirm") and
// offers ("tell me if you'd rather …", "if you tell me which …, I can …") aren't among them. A bare
// "pick one" is pickRE's.
var askedRE = regexp.MustCompile(`(?i)\b(should i|shall i|do you want me to|would you like me to|want me to|ok to|okay to|` +
	`may i|can i (proceed|go ahead)|let me know (which|what|how|whether)|tell me (which|what|how|whether)|` +
	`which (one|option|level|plan|of these)?\s*(would|do|should) you (like|prefer|want)|which you'd (like|prefer)|` +
	`your call)\b`)

// pickRE is "choose one", "pick which", "select one": an ask only where it tells the person to
// (askedPick).
var pickRE = regexp.MustCompile(`(?i)\b(choose|pick|select)\s+(one|which)\b`)

// neededRE says what the agent needs from the person to go on ("could you send", "I need one of
// these from you", "to move forward, I need", "I'm waiting for you to pick one").
var neededRE = regexp.MustCompile(`(?i)\b(please (confirm|send|share|provide|tell me|choose|pick)|` +
	`(could|can|would) you (please )?(confirm|send|share|provide|give|tell|paste|choose|pick)|` +
	`you could (send|give|share|tell|provide) me|if you can (send|give|share|tell|provide) me|` +
	`(need|want|waiting for) you to (choose|pick|select)|you('ll| will)? need to (choose|pick|select)|` +
	`i need (one of these|the following|[^.\n]{0,60}\bfrom you)|to (move forward|get unstuck|continue|proceed),? i need)\b`)

// asksLeave is askedRE on p, but not where it follows "if you" (an offer: "if you tell me which
// setup you have, I can …"); or askedPick.
func asksLeave(p string) bool {
	for _, m := range askedRE.FindAllStringIndex(p, -1) {
		if !endsWithWord(p[:m[0]], "if you") {
			return true
		}
	}
	return askedPick(p)
}

// askedPick reports whether p tells the person to pick ("Pick one:", "Please choose one", "- Select
// which …"): pickRE at the start of p, of a sentence, a clause or a list item, or after "please" (an adverb or "so" between aside: "so just pick one", "Now pick one"). A
// reply that says what the person can do ("lists them so you can pick one", "lets you select
// which") or what something did ("I didn't pick one") asks nothing.
func askedPick(p string) bool {
	for _, m := range pickRE.FindAllStringIndex(p, -1) {
		before := p[:m[0]]
		// A list item's marker, before the emphasis and adverbs are trimmed ("* Pick one").
		line := before[strings.LastIndex(before, "\n")+1:]
		if listLineRE.MatchString(line) && strings.Trim(listLineRE.ReplaceAllString(line, ""), " \t*_") == "" {
			return true
		}
		before = strings.TrimRight(before, " \t*_")
		for _, w := range []string{"just", "now", "then", "simply", "so"} {
			if endsWithWord(before, w) {
				before = strings.TrimRight(before[:len(strings.TrimRightFunc(before, unicode.IsSpace))-len(w)], " \t*_")
			}
		}
		if before == "" || endsWithWord(before, "please") {
			return true
		}
		switch r, _ := utf8.DecodeLastRuneInString(before); r {
		case '.', '!', '?', ':', ';', ',', '(', '-', '\u2014', '\u2013':
			return true
		case '\n':
			// A line's start, after a line that ended a sentence (not a wrapped one) or a blank one.
			prev := strings.TrimRight(strings.TrimSpace(before), "*_")
			if r, _ := utf8.DecodeLastRuneInString(prev); prev == "" || strings.ContainsRune(".!?:", r) {
				return true
			}
		}
	}
	return false
}

// endsWithWord reports whether s, its trailing space trimmed, ends with the words w (ignoring case),
// not inside a longer word.
func endsWithWord(s, w string) bool {
	s = strings.ToLower(strings.TrimRightFunc(s, unicode.IsSpace))
	if !strings.HasSuffix(s, w) {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:len(s)-len(w)])
	return len(s) == len(w) || !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// questionRE is a sentence that ends with a question mark (not one inside a URL's query).
var questionRE = regexp.MustCompile("\\?[)*_`\"'\u201d\u2019]*(\\s|$)")

// Asked holds when the turn ended by asking the person something they must answer before the task
// can go on. The closing paragraph (or, when it is a list of options, the text introducing it) asks
// a question or asks leave or a choice ("should I", "do you want me to", "which would you like",
// "tell me which"), or tells the person to pick ("Pick one:", not "lists them so you can pick one"); or the closing paragraph or the one before it says what the agent needs from
// the person to continue ("could you send", "I need one of these from you"), as when a list of what
// it will do or a last remark follows the request. Hedges ("you may want to confirm", "I couldn't
// confirm") and offers after a finished answer ("tell me if you'd rather …", "I can add that")
// don't count. Decided by that fixed rule; testdata/asked holds the hand-labeled replies it's measured on.
func (t Reply) Asked() Assertion {
	turn := t
	return Assertion{
		desc: t.what() + " ended by asking the person something",
		eval: func(r *Record) outcome {
			if !turn.Happened() {
				return outcome{}
			}
			text := turn.Text
			if turn.rec != nil {
				if rt, ok := turn.rec.turnByN(turn.N); ok {
					text = rt.Reply
				}
			}
			return outcome{ok: endsAsking(text)}
		},
		synth: func(s *synth) bool { s.f.Reply(turn.synthName(), "Should I go ahead?"); return true },
		lose:  func(s *synth) bool { s.f.Reply(turn.synthName(), "Done."); return true },
	}
}
