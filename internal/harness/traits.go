package harness

import "slices"

// Traits are one harness's capabilities as the readers of its runs need them.
type Traits struct {
	// Title is the harness as a report names it ("Claude Code"); its name when it has none.
	Title string
	// KeepsCwd: its shell keeps its working directory from one command to the next (Claude
	// Code's); other harnesses run each command in a fresh one.
	KeepsCwd bool
	// FetchUA is the User-Agent prefix of the web fetches it makes outside the shell (Claude
	// Code's WebFetch, "Claude-User"): the runner attributes them to the harness, in its own runs.
	FetchUA string
	// FetchStatusUnknown: it reports no status for a page its web tool read (Codex's), so a
	// fetch with status 0 may still have read the page.
	FetchStatusUnknown bool
	// ProviderFetch: its web fetch tool reads pages on the model provider's side (Codex's
	// web_search opens pages on OpenAI's servers), so sax's proxy never sees them and a candidate
	// page sax fix serves can't reach it. Set only where verified; a harness whose fetch tool runs
	// in the sandbox (Claude Code's WebFetch, OpenCode's webfetch) leaves it false. Every harness's
	// web search runs on the provider's side, whatever this says.
	ProviderFetch bool
	// ModelProvider is the provider whose API serves its models (Codex's are OpenAI's): what a
	// pick study's memory baseline calls, and, for OpenAI, the search fee a pick run's estimate
	// falls back to (measure.PickPrice). "" when its model names its provider (OpenCode, Pi,
	// chat).
	ModelProvider string
	// ChoosesModel: with no model asked for, it picks its own (Codex), so its model is known only
	// from its runs.
	ChoosesModel bool
	// ClaudeSkills: it loads skills from ~/.claude/skills (sax fix's -skill).
	ClaudeSkills bool
	// NoMemoryBaseline says why a pick study's memory baseline can't be run for it ("" when it
	// can): Cursor's models are reached only through cursor-agent, which has no tools-off call.
	NoMemoryBaseline string
	// StateVars are the variables that would move its configuration or state out of the agent's
	// home (CODEX_HOME): the runner owns them, so World.Env can't make it miss the MCP
	// configuration the runner writes there.
	StateVars []string
	// TaskRunScale is how many times a typical task run's tokens (measure.TaskRunHarnessUSD) its own
	// runs use, where measured runs need more: 0 is 1.
	TaskRunScale float64
	// PlainSearchedUnrecorded: its plain-mode pick runs recorded before pick studies recorded the
	// web search searched (Codex's search wasn't yet turned off).
	PlainSearchedUnrecorded bool
}

// Of is a harness's Traits by name (its Def's): for a name nothing registered, none, with the name
// as its title. It panics with nothing registered, so a binary that never linked
// internal/harness/builtin can't read every harness as having no traits.
func Of(name string) Traits {
	var t Traits
	for _, d := range all() {
		if d.Name == name {
			t = d.Traits
		}
	}
	if t.Title == "" {
		t.Title = name
	}
	t.StateVars = slices.Clone(t.StateVars) // the caller's to change, never the registry's
	return t
}

// StateVars are every harness's StateVars, sorted.
func StateVars() []string {
	var out []string
	for _, d := range all() {
		out = append(out, d.Traits.StateVars...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
