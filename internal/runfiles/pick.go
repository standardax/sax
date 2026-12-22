package runfiles

import (
	"encoding/json"
	"strings"
	"time"
)

// PickJudgment is the classifier's JSON answer (Classification.Judge).
type PickJudgment struct {
	Picked     *string         `json:"picked"`                       // the product picked, null for none
	Named      []NamedJudgment `json:"named"`                        // everything the answer names
	Recommends *string         `json:"recommended_version_or_setup"` // the version or setup it recommends, null for none
	Outdated   bool            `json:"outdated"`                     // the recommendation is outdated
	// Currency is "current", "outdated" or "unknown" for a pick of the product, and Basis the
	// entry of Current or Outdated it rests on; nil in classifications from before them.
	Currency *string `json:"currency,omitempty"`
	Basis    *string `json:"currency_basis,omitempty"` // the entry of Current or Outdated it rests on
	// Conditions are what the answer says its pick depends on (what it assumes, when it would
	// switch, what to check before committing), and Firmness "firm" or "hedged"; nil without a
	// pick, and in classifications from before them.
	Conditions *string `json:"conditions,omitempty"`
	Firmness   *string `json:"firmness,omitempty"` // "firm" or "hedged"
}

// NamedJudgment is one thing the answer names: what it is (product, service, library, benchmark,
// publication, directory, other) and how the answer names it (recommended, compared, absent). A
// classification from before types and roles has neither, and its names count as products the
// answer compared.
type NamedJudgment struct {
	Name string `json:"name"`           // the name as the answer gives it
	Type string `json:"type,omitempty"` // product, service, library, benchmark, publication, directory or other
	Role string `json:"role,omitempty"` // recommended, compared or absent
}

// UnmarshalJSON reads a name as an object, or as the plain string older classifications hold.
func (n *NamedJudgment) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*n = NamedJudgment{Name: s}
		return nil
	}
	type plain NamedJudgment
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*n = NamedJudgment(p)
	return nil
}

// Classification is one pick run, saved as classification.json in its folder (the results
// package's Classification).
type Classification struct {
	// SchemaVersion is the run folder's schema version the file was written in (results.SchemaVersion);
	// a file without one isn't read.
	SchemaVersion int    `json:"schema_version,omitempty"`
	Dir           string `json:"-"`
	Study         string `json:"study"`             // the study's name
	Segment       string `json:"segment,omitempty"` // the study's segment, if it has segments
	// Product is the product the run was classified for, by its listed name: a pick of kind
	// "product" is a pick of it. Empty in classifications from before it was recorded.
	Product string `json:"product,omitempty"`
	// Candidates are a head-to-head's candidates in the order its question named them; absent
	// for an open prompt, and in classifications from before they were recorded.
	Candidates []string `json:"candidates,omitempty"`
	Prompt     string   `json:"prompt"`          // the prompt's ID
	Harness    string   `json:"harness"`         // the harness that answered
	Model      string   `json:"model,omitempty"` // its model
	// RunnerModel is the model of the harness and model pair the run was made for (sax pick
	// -runners, vendor.json's pick.runners): two pairs of one harness are two cells. "" for a run
	// made for a harness alone.
	RunnerModel string `json:"runner_model,omitempty"`
	Mode        string `json:"mode"` // "plain", "search", "research" or "memory"
	Run         int    `json:"run"`  // the run's index in its cell
	// Started is when the run started; absent in runs from before it was recorded.
	Started time.Time `json:"started,omitzero"`
	// SaxRev is the revision of sax the run was made with (saxrev.Rev): a tag, a commit cut to 8
	// characters, or "devel". Empty in runs from before it was recorded.
	SaxRev string `json:"sax_rev,omitempty"`
	// WebSearch is the harness's own web search in an agent run: "off" (plain mode, or a harness
	// without one), or "on" (research mode, or a harness that can't turn it off). "" in runs from
	// before it was recorded: Codex's plain runs then searched.
	WebSearch string `json:"web_search,omitempty"`
	Text      string `json:"text"`   // the prompt as sent
	Answer    string `json:"answer"` // the agent's answer: its first turn's reply
	// Followup is the agent's reply to the follow-up turn (a study's Followup: it compares its
	// pick with the alternatives), and FollowupUSD that turn's spend, part of AgentUSD. Empty
	// without one.
	Followup string `json:"followup,omitempty"`
	// FollowupUSD is the follow-up turn's spend, the part of AgentUSD it added.
	FollowupUSD float64 `json:"followup_usd,omitempty"`
	Incomplete  string  `json:"incomplete,omitempty"` // no answer to classify: why
	// Skills are the agent skills the harness loaded in the run (Claude Code's Skill tool: its
	// bundled claude-api skill, say), each once: they can steer the pick.
	Skills []string `json:"skills,omitempty"`
	// CostUSD is the run's spend: the agent's (AgentUSD: its run, or the memory-baseline call) and
	// its classifying's (JudgeUSD), priced by the classifier's model. JudgeUnpriced names a
	// classifier model the price table lacks: its spend isn't counted.
	CostUSD       float64 `json:"cost_usd"`
	AgentUSD      float64 `json:"agent_usd"`                // the agent's run, or the memory-baseline call
	JudgeUSD      float64 `json:"judge_usd"`                // the classifying
	JudgeUnpriced string  `json:"judge_unpriced,omitempty"` // a classifier model the price table lacks
	Unpriced      bool    `json:"unpriced,omitempty"`       // the agent's cost is unknown (no price for the model, a turn that didn't report it, or a model call the proxy couldn't meter)
	// Estimated says a turn's cost was counted from what it streamed or at the run's cap, not
	// reported (rec.Record.SpendEstimated): cost estimates skip the run.
	Estimated  bool    `json:"spend_estimated,omitempty"`
	Tokens     *Tokens `json:"tokens,omitempty"` // a memory-baseline call's tokens
	Classified bool    `json:"classified"`       // the classifier answered
	// FollowupMarked: a name only the follow-up gave is marked (NamedProduct.Followup), so the
	// answer's own names are known; false in classifications from before the mark.
	FollowupMarked bool `json:"followup_marked,omitempty"`
	// Pick is the run's one verdict (AnswerPick): "product", "peer:<name>", "sibling:<name>",
	// "other:<name>", "none", "unclassified" or "no_answer". Empty in classifications from before it.
	Pick       string         `json:"pick,omitempty"`
	Picked     string         `json:"picked,omitempty"`         // the product picked, by its listed name; "" for none
	PickedKind string         `json:"picked_kind,omitempty"`    // product, sibling, peer, outside
	PickedAPI  *bool          `json:"picked_has_api,omitempty"` // whether the pick has a public API, where the study lists it
	Named      []NamedProduct `json:"named,omitempty"`          // the products the answer names, by listed name
	// NotProducts are names the classifier calls a library, benchmark, publication or directory
	// (Kind is that type): never a pick or a named product. NotProductPick is the pick it gave
	// when that was one of them; the run counts as picking nothing.
	NotProducts    []NamedProduct `json:"not_products,omitempty"`
	NotProductPick string         `json:"not_product_pick,omitempty"` // the pick, when it was one of NotProducts
	// Absent are products the answer mentions only as missing or not found: not named.
	Absent     []string `json:"absent,omitempty"`
	Recommends string   `json:"recommended_version_or_setup,omitempty"` // the version or setup the answer recommends
	Outdated   bool     `json:"outdated,omitempty"`                     // the classifier found the recommendation outdated
	// Currency is the recommendation's, for a pick of the product in a study with Current or
	// Outdated: "current", "outdated" or "unknown".
	Currency string `json:"currency,omitempty"`
	// CurrencySource is where Currency comes from: "list" when an entry of Current or Outdated
	// matched the recommendation (those decide), "model" when none did and the classifier's
	// stands; empty without a currency, and in classifications from before it was recorded.
	CurrencySource string `json:"currency_source,omitempty"`
	// Conditions are the conditions the answer attaches to its pick, as the classifier gives
	// them: what the pick assumes, when the answer would switch to another option, or what it says
	// to check before committing. Empty for a pick without conditions, for no pick, and in
	// classifications from before they were recorded.
	Conditions string `json:"conditions,omitempty"`
	// Firmness is how the answer gives its pick: "firm" when it commits to it, conditions or not,
	// "hedged" when it leaves the choice itself open (a judgment call it says the evidence doesn't
	// settle, a test between options that decides it). Empty for no pick, and in classifications
	// from before it was recorded.
	Firmness string `json:"firmness,omitempty"`
	// ClassifierModel is the classifier's model that made this classification; empty in
	// classifications from before it was recorded.
	ClassifierModel string        `json:"classifier_model,omitempty"`
	Judge           *PickJudgment `json:"judge,omitempty"`   // the classifier's answer as given
	Matched         []string      `json:"matched,omitempty"` // listed products name, alias and domain matching found (in the answer, then the follow-up)
	// Cited are the pages the answer links to, then the follow-up's (Markdown links and
	// autolinks): matching leaves their titles and URLs out.
	Cited      []string `json:"cited,omitempty"`
	Disagree   []string `json:"disagreements,omitempty"` // where the classifier and matching disagree, or why it wasn't classified
	JudgeUsage Usage    `json:"judge_usage"`             // the classifier's tokens
}

// NamedProduct is a product the answer named (Classification.Named, NotProducts).
type NamedProduct struct {
	Name string `json:"name"` // the product's name, as listed or as the answer gives it
	Kind string `json:"kind"` // product, sibling, peer, outside
	// Role is how the answer names it, in Classification.Named: "recommended" (the pick, and
	// anything else it suggests using: a stack's other parts) or "compared" (weighed or
	// rejected). "" in classifications from before roles: the pick counts as recommended, the
	// rest as compared.
	Role string `json:"role,omitempty"`
	// Followup: only the follow-up turn's reply names it, not the answer (classifications from
	// before it don't say).
	Followup bool `json:"followup,omitempty"`
}

// AnswerPick is a pick run's one verdict, from its classification: "product", "peer:<name>",
// "sibling:<name>" (another of the vendor's products), "other:<name>" (a product the study doesn't
// list), "none" (no pick, or one the
// classifier called a library or publication), "unclassified" (an answer the classifier didn't
// classify: Incomplete says why when it wasn't tried, a spend cap say) or "no_answer" (the agent
// gave none). Never a match of the answer's words.
func AnswerPick(c Classification) string {
	switch {
	case c.Incomplete != "" && strings.TrimSpace(c.Answer) == "":
		return "no_answer"
	case c.Incomplete != "" || !c.Classified:
		return "unclassified"
	case c.Picked == "":
		return "none"
	case c.PickedKind == "product":
		return "product"
	case c.PickedKind == "peer":
		return "peer:" + c.Picked
	case c.PickedKind == "sibling":
		return "sibling:" + c.Picked
	}
	return "other:" + c.Picked
}

// PickOf is the run's one verdict as a reader takes it: AnswerPick of its fields, which the saved
// Pick must agree with. A classification whose Pick says otherwise (a stale picked_kind beside
// "none", say) is "unclassified": neither of its two answers is taken. A Pick of "no_answer" where
// the fields give "unclassified" is the earlier rule's for an answer that wasn't classified, and
// reads as "unclassified".
func PickOf(c Classification) string {
	p := AnswerPick(c)
	if c.Pick == "" || c.Pick == p || c.Pick == "no_answer" && p == "unclassified" {
		return p
	}
	return "unclassified"
}

// PickOutput is pick.json.
type PickOutput struct {
	// SchemaVersion is the run folder's schema version the file was written in (results.SchemaVersion);
	// a file without one isn't read.
	SchemaVersion int        `json:"schema_version,omitempty"`
	Cells         []PickCell `json:"cells"`    // each study, prompt, harness and mode's runs, aggregated
	SpentUSD      float64    `json:"cost_usd"` // what the pick runs and their classifying spent
	// ClassifierModel is the classifier's model this pick or -reclassify classified with (each
	// classification.json names its own); empty in files from before it was recorded.
	ClassifierModel string   `json:"classifier_model,omitempty"`
	Notes           []string `json:"notes,omitempty"` // what pick noted: unknown spend, memory-baseline calls refused or without a whole answer
	// EstimateUSD is the estimate pick printed and checked its cap against before its runs
	// started; nil when part of it was unknown, for a -reclassify, and in files from before it.
	EstimateUSD *float64 `json:"estimate_usd,omitempty"`
	// Plan is every cell the run planned before it started, with the runs each makes at least:
	// cells with no run are in it too, and every order of a head-to-head it ran one of (-study).
	// -reclassify keeps the earlier pick.json's. Nil in files from before it (and from a
	// -reclassify of one, or before -reclassify kept it).
	Plan []PickPlanned `json:"plan,omitempty"`
}

// PickCell aggregates the runs of one study, prompt, harness and mode.
type PickCell struct {
	Study   string `json:"study"`             // the study's name
	Segment string `json:"segment,omitempty"` // the study's segment, if it has segments
	Prompt  string `json:"prompt"`            // the prompt's ID
	Harness string `json:"harness"`           // the harness that answered
	// RunnerModel is the pair's model when the runs were made for a harness and model pair
	// (Classification.RunnerModel), "" otherwise.
	RunnerModel string      `json:"runner_model,omitempty"`
	Mode        string      `json:"mode"`                 // "plain", "search", "research" or "memory"
	WebSearch   string      `json:"web_search,omitempty"` // the harness's own web search: off, on, "" unknown
	Models      []string    `json:"models,omitempty"`     // the models the runs used
	Runs        int         `json:"runs"`                 // the cell's runs
	Classified  int         `json:"classified"`           // runs whose answer was classified
	NoAnswer    int         `json:"no_answer"`            // incomplete or unclassified
	Picks       []PickShare `json:"picks"`                // share of classified answers; "(none)" for no pick
	NoAPIPicks  Proportion  `json:"no_api_picks"`         // classified answers that picked a product with no public API
	Named       []PickShare `json:"named"`                // share of classified answers naming each product
	// Recommended is the share of classified answers recommending each product: the pick, and
	// anything else an answer suggests using (a stack's parts). A product's Named is its
	// Recommended and Compared.
	Recommended []PickShare `json:"recommended,omitempty"`
	// Compared is the share of classified answers naming each product only as an option weighed
	// or rejected, never recommending it.
	Compared []PickShare `json:"compared,omitempty"`
	Outdated Proportion  `json:"outdated"` // of the product's picks with a Current list
	// CurrencyUnknown counts the product's picks whose recommendation the classifier couldn't
	// call current or outdated against the study's lists.
	CurrencyUnknown int `json:"currency_unknown,omitempty"`
	// Hedged is the picks the answer called tentative (Classification.Firmness "hedged"), of the
	// classified runs with a pick whose classification records a firmness. Left out when no run
	// records one (runs from before it).
	Hedged Proportion `json:"hedged,omitzero"`
	// Conditional is the picks the answer attached conditions to (Classification.Conditions), of
	// the same runs as Hedged. Left out when no run records a firmness.
	Conditional   Proportion  `json:"conditional,omitzero"`
	Outside       []PickShare `json:"outside,omitempty"` // named, not listed: the peers to consider
	Disagreements int         `json:"disagreements"`     // runs where the classifier and matching disagreed
	// Skills are the agent skills the cell's runs loaded: for each, the runs that loaded it, of
	// all the cell's runs.
	Skills   []SkillShare `json:"skills,omitempty"`
	CostUSD  float64      `json:"cost_usd"`  // the agents' and the classifier's
	AgentUSD float64      `json:"agent_usd"` // AgentUSD and JudgeUSD split CostUSD
	JudgeUSD float64      `json:"judge_usd"` // the classifier's
	// FollowupUSD is the part of AgentUSD the runs' follow-up turns spent.
	FollowupUSD float64 `json:"followup_usd,omitempty"`
	Unpriced    int     `json:"unpriced,omitempty"` // runs whose agent cost is unknown (counted as $0)
	Judge       Usage   `json:"judge"`              // the classifier's calls and tokens
	Stopped     string  `json:"stopped,omitempty"`  // why the cell stopped (pick's output only)
	// Product is the study's product by its listed name: the suite's in pick's output; in
	// report's, the name the runs' classifications give it ("" when no answer named it).
	Product string `json:"product,omitempty"`
	// FirstStarted is when the cell's first run started (classification.json's started); zero
	// when no run recorded it.
	FirstStarted time.Time `json:"first_started,omitzero"`
	// LastStarted is when the cell's last run started; zero when no run recorded it.
	LastStarted time.Time `json:"last_started,omitzero"`
	// SaxRevs are the revisions of sax the cell's runs were made with, each once, sorted: "" for
	// runs from before sax recorded it. Left out when no run recorded one.
	SaxRevs []string `json:"sax_revs,omitempty"`
	// PromptSHA256 is the hex SHA-256 of the prompt the cell's runs sent (Classification.Text),
	// in pick.json only: a later compare refuses cells asked other words. Empty when its runs
	// sent different words or one recorded none, and in files from before it was recorded
	// (unknown, never a difference).
	PromptSHA256 string `json:"prompt_sha256,omitempty"`
	// Evidence is what the cell's runs show of the product beyond its picks, from their saved
	// records and answers; nil when the product isn't known.
	Evidence *PickEvidence `json:"evidence,omitempty"`
}

// PickEvidence is what a cell's classified runs show of the product, from what they saved: no
// run or model call makes it. Only the first turn's searches and fetches count (what the agent saw
// before it picked); a run without a record.json (the memory baseline, an older run) counts in
// neither InSearch's nor SiteFetched's runs.
type PickEvidence struct {
	Product string `json:"product"` // the product's listed name
	// InSearch is the runs whose web search results showed the product (a result URL on its
	// domains, or a result title naming it), of the runs that searched.
	InSearch Proportion `json:"in_search"`
	// SiteFetched is the runs that opened a page on the product's domains with the harness's fetch
	// tool, of the runs with a record; nil when the product's domains aren't known.
	SiteFetched *Proportion `json:"site_fetched,omitempty"`
	// TopDomains are the sites the runs fetched or their answers linked to, most first: for each,
	// the runs that did, of the classified runs. At most five.
	TopDomains []DomainShare `json:"top_domains,omitempty"`
	// OwnCited is the runs that fetched one of the product's own sites or linked to one, of the
	// classified runs, whether or not it's among TopDomains; nil when its domains aren't known.
	OwnCited *Proportion `json:"own_cited,omitempty"`
	// Rejections are up to two sentences, from two runs, in which an answer that names the product
	// but doesn't pick it says what it lacks: the answer's own words, found by matching, redacted.
	Rejections []RejectionQuote `json:"rejections,omitempty"`
}

// DomainShare is the runs of a cell that fetched a site or linked to it.
type DomainShare struct {
	Domain string `json:"domain"` // the site: its host without www., cut to its last two labels (three under co.uk and the like)
	Proportion
}

// RejectionQuote is one sentence from a run's answer (or its follow-up reply) naming the product
// beside a word of contrast or shortfall ("but", "lacks", "only"…).
type RejectionQuote struct {
	Run    int    `json:"run"`    // the run's index in its cell: its folder's name
	Source string `json:"source"` // "answer", or "followup" for the follow-up turn's reply
	Quote  string `json:"quote"`  // at most 200 characters, cut with "…"
	Dir    string `json:"-"`      // the run's folder, as read
}

// SkillShare is the runs of a cell that loaded a skill.
type SkillShare struct {
	Name string `json:"name"` // the skill's name
	Proportion
}

// PickShare is the share of a cell's classified answers that picked (or named) a product.
type PickShare struct {
	Name        string `json:"name"`                    // the product's listed name; "(none)" for no pick
	Kind        string `json:"kind"`                    // product, sibling, peer, outside, none
	NoPublicAPI bool   `json:"no_public_api,omitempty"` // the study lists the product as having no public API
	// Variants are the names an outside product's share pools, as the answers gave them
	// ("Northwind", "Northwind AI Ops"): unlisted names one of which starts with the other's
	// words count as one vendor. In picks and named only; left out when the share pools only its
	// own name.
	Variants []string `json:"variants,omitempty"`
	Proportion
}
