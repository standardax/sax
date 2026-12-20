package saxcmd

import "strings"

// commandTree is sax help (and sax -h): what a person types first.
const commandTree = `sax runs real coding agents against your product and shows where they fail to find it,
pick it or use it. Then it proves whether your fix works.

Start:
  sax test <domain>        no config yet: the free find test, plus the brief to start sax.yaml
  sax doctor               is this machine ready? Docker, images, keys
  sax validate             is sax.yaml right? offline (--live tests reference runs)

Then:
  sax test [stage]         run all stages (quick unless --full) or one: find, pick, use
  sax fix <case> <change>  prove a change on one failing case (paired runs until settled)
  sax report <folder>      what a test found, and why

Stages:
  find    can agents find your product and connect to it? (free: no agents run)
  pick    do agents pick it over the alternatives?
  use     can agents do the work? (with your API key; --keyless, --no-account)

A change: --pages <origin>=<dir>  --skill <dir>  --package <spec>  --shim <json>  --files <src>=<dest>
Before you spend: --dry-run shows the plan and cost, and runs nothing. --max-usd caps spend.
After you ship: run sax test again, then sax report --compare <older> <newer>
In CI and agents: --fail-on <metric>, --format json, --non-interactive

More: auth  config  version  help <command|topic>`

// commandTreeShown is the command tree as the binary run prints it: sax-check (its old name) keeps
// the tree it printed before sax version, which it doesn't run.
func commandTreeShown() string {
	if invokedAs == oldName {
		return strings.Replace(commandTree, "More: auth  config  version  help", "More: auth  config  help", 1)
	}
	return commandTree
}

// verbUsage is each command's own help (sax help <command>, sax <command> -h): its forms and
// flags; the flags of the run it starts are listed by the run itself (-h after the form).
var verbUsage = map[string]string{
	"test": `sax test [find|pick|use|<domain>] [flags]

  sax test                 every stage the config runs: quick unless --full. A vendor.json of tasks: the
                           probe and one keyless run of each task with one agent, capped at $5 (the pick
                           study runs with --full). A config: find, then use's quick cases on one harness
                           (--harness's, else sax.lock's pinned one, else Claude Code's when its key is
                           set), in one output; --full needs --harness unless sax.lock pins harnesses.
  sax test find            find: the static probe of the site, docs, robots.txt, llms.txt, OpenAPI and MCP
                           (free; prints a case per check, --out <dir> saves its run folder)
  sax test pick            pick: the pick study, open prompts and head-to-heads
  sax test use             use: the cases (a config) or the tasks with the key (a vendor.json of tasks);
                           --full every case (--harness, or sax.lock's pinned harnesses), --keyless runs
                           them without a key, --no-account without an account, --list lists what would run
  sax test <domain|url>    no config yet: the free probe and the authoring brief, printed (--out <dir> writes
                           brief.md, brief.json and probe.json; --local, --cli, --cli-bin, --openapi, --mcp,
                           --docs)

  --config <file>   the config (default: the one in this folder)
  --out <dir>       where the run folder goes (paid tests always save one: sax-<stage>-<time> by default)
  --full            run everything (bare sax test)
  --dry-run         the plan and its cost; nothing runs
  -v, --verbose     every row with its facts and evidence (test, test find, pick, use, <domain>, --dry-run); the
                    whole brief
  --fail-on <metric>:max|min=<n>[%]   fail CI on a threshold (find.*, pick.*, use.*)
  sax test <stage> -h lists the stage's own flags.

Exit codes: 0 done (findings are results, not failures); 1 a run or env step failed; 2 usage or config;
3 the cost cap; 4 a --fail-on threshold broke; 5 too little was graded to judge one.`,
	"fix": `sax fix <case> [change flags]

  Proves a change on one failing case: paired runs of live and your change until the result is settled
  (or -n pairs). The change: --pages <origin>=<dir>, --skill <dir>, --package <spec>, --shim <json>,
  --files <src>=<dest>; -base <commit> for a change to the config itself.

  --max-usd <cap>  the most its runs may spend: required (--dry-run prices a pair and the range)
  --out <dir>      where the run folder goes (always saved: sax-fix-<time> by default)
  --dry-run        the plan and its cost; nothing runs
  sax fix <case> -h lists every flag.`,
	"report": `sax report <folder>... [flags]

  sax report <folder>                     what a test found, and why (-failures: the evidence behind each failure);
                                          a quick run's folder too, no flag needed
  sax report <folder> --case <id>         one case: its attempts, why each ended as it did, their folders
  sax report --compare <older> <newer>    each check's passes in both, and whether it went up or down
  sax report <folder> --outcomes          the cases' outcomes and their judges' calibration
  sax report <folder> --rebuild           write a check's report again (--regrade: grade it again)
  sax report <folder> --regrade           grade a saved run again: a check's folder, a pick study's
                                          answers (the classifier: --dry-run estimates it, --max-usd caps
                                          it), or one case's run with --case <id>`,
	"validate": `sax validate [flags]

  sax validate                  is the config right? offline: every requirement proven, samples checked
  sax validate --live           against the product: each case's reference run (spends; asks first)
  sax validate --judges         the judges against their labeled examples
  sax validate --examples       the config's own examples: fake records that must grade as it says
  sax validate --autofix        fix what config check can fix (--dry-run shows it)
  sax validate --accept <dir>   accept a reviewed run: writes sax.lock
  sax validate --config <file> -h lists every flag.`,
	"doctor": `sax doctor [--for find|pick|use] [--config F] [--harness h,...] [--format json]

  Checks what a test needs, without running one: Docker, the images, the keys (never printed), the
  proxy's build. --for checks one stage's needs (find needs no Docker and no key).`,
	"auth": `sax auth mcp -out <ref> <url>

  Signs in to an OAuth MCP server once and saves its token where <ref> says (a variable, op:// or gcpsm://).`,
	"config": configUsage,
	"key":    keyUsage,
	"version": `sax version [--format json]

  Prints sax's version and the commit it was built from (the same line as sax -version); --format json
  prints it as sax.version.v1.`,
}
