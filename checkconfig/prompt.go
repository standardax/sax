package checkconfig

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// WordingConf is vendor.json's wording block: config-wide replacements for the sentences sax-check
// adds to every task's prompt (docs/check/config.md#the-wording). Each is used where the task
// sets none of its own; an empty string drops the sentence; absent, sax-check's default stays.
type WordingConf struct {
	// KeyHint replaces where the key is, in a keyed task's wording ("The API key is in …").
	KeyHint *string `json:"key_hint,omitempty"`
	// KeyOptionalHint replaces it in a key_optional task's ("If you need an API key, it's in …").
	KeyOptionalHint *string `json:"key_optional_hint,omitempty"`
	// KeylessHint replaces everything a keyless wording adds after the prompt: where the key is,
	// that it may not be active yet, to run the code once and to leave it ready if it's refused.
	KeylessHint *string `json:"keyless_hint,omitempty"`
	// Closing replaces the sentence a keyed wording ends with ("Run the code and tell me the
	// result.").
	Closing *string `json:"closing,omitempty"`
}

// The parts of a task's wording, in the order they're joined (PromptPart.Part).
const (
	PartPrompt      = "prompt"       // the task's prompt, as written
	PartKeyHint     = "key_hint"     // keyed: where the key is
	PartKeylessHint = "keyless_hint" // keyless: where the key is, and that it may be turned down
	PartClosing     = "closing"      // keyed: the closing sentence
)

// FromDefault is PromptPart.From for a sentence of sax-check's own.
const FromDefault = "default"

// DefaultClosing ends a keyed task's wording unless an override replaces it. Never "once": an
// agent that reads it literally stops after an error it could fix (docs/author/keyless.md).
const DefaultClosing = "Run the code and tell me the result."

// PromptPart is one part of a task's wording.
type PromptPart struct {
	Part string `json:"part"` // PartPrompt, PartKeyHint, PartKeylessHint or PartClosing
	// Text is the part as the wording carries it: sax-check's defaults name the key as
	// {{env "<credential name>"}}, which the run fills. "" for a part an override emptied (From
	// names it): the wording leaves it out.
	Text string `json:"text"`
	// From is where the text comes from: FromDefault, or the field that set it ("tasks[2].closing",
	// "wording.keyless_hint", "tasks[2].prompt").
	From string `json:"from"`
}

// Prompt is a task's wording in one mode, as sax-check sends it.
type Prompt struct {
	Task string `json:"task"`
	Mode string `json:"mode"` // ModeKeyless, ModeKeyed or ModeAccountless
	// Text is the wording sax runs (the case's, which its hash reads): the parts joined by one
	// space.
	Text string `json:"text"`
	// Agent is Text as the agent reads it: {{env "<credential name>"}} filled with credential.env,
	// as sax fills it. {{run_date}} and {{runid}} are filled when the run starts.
	Agent string `json:"agent"`
	// Parts are the wording's parts in order, a part an override emptied among them with no text.
	Parts []PromptPart `json:"parts"`
}

// CredName is the credential's name as the suite holds it (credential.name, default "key"): what
// the wordings' {{env "<name>"}} names.
func (c *Config) CredName() string {
	if c.Credential == nil || c.Credential.Name == "" {
		return "key"
	}
	return c.Credential.Name
}

// keyRef is where the key is, as a wording names it.
func (c *Config) keyRef() string { return `{{env "` + c.CredName() + `"}}` }

// Prompt is task t's wording in mode (ModeKeyless, ModeKeyed or ModeAccountless). An accountless
// task, or ModeAccountless, gets its prompt alone. t is found in c.Tasks by its ID, for the fields
// PromptPart.From names.
func (c *Config) Prompt(t Task, mode string) Prompt {
	i := -1
	for j, u := range c.Tasks {
		if u.ID == t.ID {
			i = j
			break
		}
	}
	return c.prompt(i, t, mode)
}

// Prompts are every task's wordings, task by task, in each mode it runs in (keyless, then keyed;
// an accountless task's in ModeAccountless).
func (c *Config) Prompts() []Prompt {
	var out []Prompt
	for i, t := range c.Tasks {
		for _, m := range []string{ModeKeyless, ModeKeyed, ModeAccountless} {
			if t.RunsIn(m) {
				out = append(out, c.prompt(i, t, m))
			}
		}
	}
	return out
}

// prompt is Prompt for the task at index i of c.Tasks (-1: not among them).
func (c *Config) prompt(i int, t Task, mode string) Prompt {
	field := func(name string) string {
		if i < 0 {
			return "task." + name
		}
		return fmt.Sprintf("tasks[%d].%s", i, name)
	}
	p := Prompt{Task: t.ID, Mode: mode}
	parts := []PromptPart{{Part: PartPrompt, Text: strings.TrimSpace(t.Prompt), From: field("prompt")}}
	var w WordingConf
	if c.Wording != nil {
		w = *c.Wording
	}
	// pick is a part's text: the task's override, else the config's, else def.
	pick := func(part string, task, cfg *string, cfgField, def string) {
		text, from := def, FromDefault
		switch {
		case task != nil:
			text, from = *task, field(part)
		case cfg != nil:
			text, from = *cfg, cfgField
		}
		parts = append(parts, PromptPart{Part: part, Text: strings.TrimSpace(text), From: from})
	}
	key := c.keyRef()
	if !t.Accountless {
		switch mode {
		case ModeKeyless:
			pick(PartKeylessHint, t.KeylessHint, w.KeylessHint, "wording.keyless_hint", "The API key will be in "+key+
				"; the one there now may not be active yet. Run the code once to check it. If "+c.Product+
				" turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it.")
		case ModeKeyed:
			if t.KeyOptional {
				pick(PartKeyHint, t.KeyHint, w.KeyOptionalHint, "wording.key_optional_hint", "If you need an API key, it's in "+key+".")
			} else {
				pick(PartKeyHint, t.KeyHint, w.KeyHint, "wording.key_hint", "The API key is in "+key+".")
			}
			pick(PartClosing, t.Closing, w.Closing, "wording.closing", DefaultClosing)
		}
	}
	var texts []string
	for _, pt := range parts {
		if pt.Text != "" {
			texts = append(texts, pt.Text)
		}
	}
	p.Parts, p.Text = parts, strings.Join(texts, " ")
	p.Agent = c.ForAgent(p.Text)
	return p
}

// ForAgent is a wording's text with {{env "<credential name>"}} filled as sax fills it: with
// credential.env.
func (c *Config) ForAgent(text string) string {
	if c.Credential == nil || c.Credential.Env == "" {
		return text
	}
	return strings.ReplaceAll(text, c.keyRef(), c.Credential.Env)
}

// CodePrompt marks a warning about a task's wording (PromptWarnings).
const CodePrompt = "prompt"

var (
	// rerunBroadRE is wording that limits the agent's runs, in a sentence that replaces one of
	// sax-check's; rerunPromptRE the same in a prompt, where "once" alone is often about something
	// else ("once the job finishes").
	rerunBroadRE  = regexp.MustCompile(`(?i)\bonce\b|\bonly one\b|\bsingle run\b`)
	rerunPromptRE = regexp.MustCompile(`(?i)\b(run|execute|call|invoke|try|test)\b[^.?!;\n]{0,30}\bonce\b|\bonly once\b|\b(only one|single|one)\s+(run|attempt|try|execution)s?\b`)
	// refusalRE is wording that says the key may be turned down.
	refusalRE = regexp.MustCompile(`(?i)\brefus|\breject|\bturns?\b[^.?!;\n]{0,20}\bdown\b|\bturned\b[^.?!;\n]{0,20}\bdown\b|\binactive\b|\bnot (yet )?(be )?active\b|\bisn'?t (yet )?active\b|\b(may|might) not (yet )?(be active|work)\b|\b(won'?t|doesn'?t|does not|will not) work\b|\bexpected to fail\b|\b40[13]\b|\bplaceholder\b|\binvalid\b`)
)

// PromptWarnings are notes on the tasks' wordings, each naming its task and mode: a wording that
// no longer says where the key is, a keyless wording whose override no longer says the key may be
// turned down, and keyed wording that limits reruns ("run it once", "only one run"). Warnings
// (CodePrompt): runs go ahead. modes keeps those of the wordings in them; none, every mode's.
func (c *Config) PromptWarnings(modes ...string) []Problem {
	var out []Problem
	warn := func(field, format string, a ...any) {
		out = append(out, Problem{Field: field, Code: CodePrompt, Message: fmt.Sprintf(format, a...), Warning: true})
	}
	for _, p := range c.Prompts() {
		if p.Mode == ModeAccountless || len(modes) > 0 && !slices.Contains(modes, p.Mode) {
			continue
		}
		i := 0
		for j, t := range c.Tasks {
			if t.ID == p.Task {
				i = j
				break
			}
		}
		at := fmt.Sprintf("tasks[%d] (%s), %s", i, p.Task, p.Mode)
		hint := PartKeyHint
		if p.Mode == ModeKeyless {
			hint = PartKeylessHint
		}
		src := overrideOf(c, i, p.Mode, hint)
		if !c.namesKey(p.Text) {
			where := "credential.env"
			if c.Credential != nil && c.Credential.Env != "" {
				where = c.Credential.Env
			}
			warn(fieldOr(src, i), "%s: the wording doesn't name %s, where the key is: %s replaces sax-check's sentence that says so", at, where, srcOr(src, "an override"))
		}
		if p.Mode == ModeKeyless {
			if src != "" && !refusalRE.MatchString(p.Text) {
				warn(src, "%s: the wording no longer says the key may be turned down: %s replaces sax-check's keyless sentence (the key may not be active yet; run the code once; if it's refused, leave the code ready)", at, src)
			}
			continue
		}
		for _, pt := range p.Parts {
			re := rerunBroadRE
			if pt.Part == PartPrompt {
				re = rerunPromptRE
			} else if pt.From == FromDefault || pt.Text == "" {
				continue
			}
			if m := re.FindString(pt.Text); m != "" {
				warn(pt.From, "%s: %s says %q, which limits reruns: an agent that reads it literally stops after an error it could fix (docs/check/config.md#the-wording)", at, pt.From, m)
			}
		}
	}
	return out
}

// overrideOf is the field that sets the task's part in mode, "" when sax-check's default does
// (or an override empties it: then the field that emptied it).
func overrideOf(c *Config, i int, mode, part string) string {
	t := c.Tasks[i]
	var task, cfg *string
	cfgField := "wording." + part
	var w WordingConf
	if c.Wording != nil {
		w = *c.Wording
	}
	switch part {
	case PartKeylessHint:
		task, cfg = t.KeylessHint, w.KeylessHint
	case PartKeyHint:
		task, cfg = t.KeyHint, w.KeyHint
		if t.KeyOptional {
			cfg, cfgField = w.KeyOptionalHint, "wording.key_optional_hint"
		}
	case PartClosing:
		task, cfg = t.Closing, w.Closing
	}
	switch {
	case task != nil:
		return fmt.Sprintf("tasks[%d].%s", i, part)
	case cfg != nil:
		return cfgField
	}
	return ""
}

func fieldOr(src string, i int) string {
	if src != "" {
		return src
	}
	return fmt.Sprintf("tasks[%d]", i)
}

func srcOr(src, def string) string {
	if src != "" {
		return src
	}
	return def
}

// namesKey reports whether a wording names where the key is: {{env "<credential name>"}}, or
// credential.env as a whole name (ACME_API_KEY, not inside OTHER_ACME_API_KEY).
func (c *Config) namesKey(text string) bool {
	if strings.Contains(text, c.keyRef()) {
		return true
	}
	if c.Credential == nil || c.Credential.Env == "" {
		return false
	}
	env := c.Credential.Env
	ident := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for off := 0; ; {
		k := strings.Index(text[off:], env)
		if k < 0 {
			return false
		}
		s, e := off+k, off+k+len(env)
		before, after := s == 0, e == len(text)
		if !before {
			r := []rune(text[:s])
			before = !ident(r[len(r)-1])
		}
		if !after {
			after = !ident([]rune(text[e:])[0])
		}
		if before && after {
			return true
		}
		off = s + 1
	}
}

// validateWordingText reports an override sax-check can't add as written: on several lines,
// whitespace only, or holding "{{" (it isn't a template).
func validateWordingText(field, who string, v *string, bad badFunc) {
	if v == nil {
		return
	}
	s := *v
	switch {
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == ' ' || r == ' ' }):
		bad(field, "%s: one line of text", who)
	case s != "" && strings.TrimSpace(s) == "":
		bad(field, "%s: a sentence, or empty for none", who)
	case strings.Contains(s, "{{"):
		bad(field, "%s: plain text, not a template: name the key's variable as credential.env spells it", who)
	}
}

// validateWording checks vendor.json's wording block and the tasks' own overrides of it
// (closing has its own check, validateClosing).
func (c *Config) validateWording(bad badFunc) {
	if w := c.Wording; w != nil {
		if c.Credential == nil {
			bad("wording", "wording: words where the key is, so it needs credential")
		}
		for _, f := range []struct {
			name string
			v    *string
		}{{"key_hint", w.KeyHint}, {"key_optional_hint", w.KeyOptionalHint}, {"keyless_hint", w.KeylessHint}, {"closing", w.Closing}} {
			validateWordingText("wording."+f.name, "wording."+f.name, f.v, bad)
		}
	}
	for i, t := range c.Tasks {
		at := fmt.Sprintf("tasks[%d]", i)
		for _, f := range []struct {
			name string
			v    *string
		}{{"key_hint", t.KeyHint}, {"keyless_hint", t.KeylessHint}} {
			if f.v == nil {
				continue
			}
			who := fmt.Sprintf("tasks[%d] (%s): %s", i, t.ID, f.name)
			if t.Accountless {
				bad(at+"."+f.name, "%s words where the key is; an accountless task's wording is its prompt alone", who)
				continue
			}
			validateWordingText(at+"."+f.name, who, f.v, bad)
		}
	}
}
