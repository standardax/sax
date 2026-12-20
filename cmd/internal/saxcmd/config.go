package saxcmd

import (
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/saxconfig"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/srcscan"
)

// Config is vendor.json (checkconfig.Config) with what sax-check builds from it: its suites, its
// probe's target, its report.
type Config struct {
	checkconfig.Config
	// guardsLeft is saxconfig.ErrConfigGuards when vendor.json's guards are in the config-suite
	// form, which sax-check's own fields leave out: modes that run agents refuse it.
	guardsLeft error
	// outcomes are the tasks' outcome checks, compiled, by task ID (outcome).
	outcomes map[string]*saxconfig.TaskOutcome
	// expansion is the v2 config this one was expanded from (nil for v1): the plan's identity
	// is its digest, the one this config was built from (configIdentity), never a second read.
	expansion *configv2.Expansion
	// v2Warnings are the v2 config's warnings (W-STANDARD-OFF, W-ASSET-LARGE...), for every
	// command that loads it to say (sayConfigWarnings).
	v2Warnings configv2.Diagnostics
}

// sayConfigWarnings writes a v2 config's warnings on w, one a line, each "warning: " and the
// finding, as cases mode says them: a pillar that loads the config says what config check
// would warn about.
func (c *Config) sayConfigWarnings(w io.Writer) {
	for _, d := range c.v2Warnings {
		fmt.Fprintln(w, "warning:", d.String())
	}
}

// compileOutcomes compiles every task's outcome check (tasks[].outcome) against one work budget,
// its problems pointing into vendor.json.
func (c *Config) compileOutcomes() error {
	raws := make([][]byte, len(c.Tasks))
	ats := make([]string, len(c.Tasks))
	for i, t := range c.Tasks {
		if t.HasOutcome() {
			raws[i], ats[i] = t.Outcome, fmt.Sprintf("/tasks/%d/outcome", i)
		}
	}
	os, err := saxconfig.CompileOutcomes(raws, ats)
	if err != nil {
		return err
	}
	for i, o := range os {
		if o == nil {
			continue
		}
		if c.outcomes == nil {
			c.outcomes = map[string]*saxconfig.TaskOutcome{}
		}
		c.outcomes[c.Tasks[i].ID] = o
	}
	return nil
}

// outcomeWarnings are what compiling the tasks' outcome checks warned about, in task order.
func (c *Config) outcomeWarnings() []string {
	var out []string
	for _, t := range c.Tasks {
		if o := c.outcomes[t.ID]; o != nil {
			for _, w := range o.Warnings {
				out = append(out, w.Path+": "+w.Message)
			}
		}
	}
	return out
}

// outcome is task t's outcome check, as compileOutcomes (LoadConfig) compiled it; nil when it has
// none. A task whose outcome wasn't compiled panics: running it on statuses alone would hide it.
func (c *Config) outcome(t Task) *saxconfig.TaskOutcome {
	if !t.HasOutcome() {
		return nil
	}
	o := c.outcomes[t.ID]
	if o == nil {
		panic("sax-check: task " + t.ID + "'s outcome wasn't compiled (compileOutcomes)")
	}
	return o
}

// outcomeDecides reports whether task t's outcome check decides its runs in mode, with decide the
// assertion sax-check suite makes decide ("" for sax-check's own runs): it has one, the run uses
// a key or the accountless flow (a keyless run's program may have had no working key), and no
// other check was chosen to decide.
func (c *Config) outcomeDecides(t Task, mode, decide string) bool {
	return c.outcome(t) != nil && mode != modeKeyless && (decide == "" || decide == checkcatalog.TaskOutcome)
}

// anyOutcome reports whether a task that runs in mode has an outcome check.
func (c *Config) anyOutcome(mode string) bool {
	for _, t := range c.Tasks {
		if t.RunsIn(mode) && t.HasOutcome() {
			return true
		}
	}
	return false
}

// vendor.json's parts, as checkconfig defines them.
type (
	API         = checkconfig.API
	Cred        = checkconfig.Cred
	Version     = checkconfig.Version
	RuleConf    = checkconfig.RuleConf
	Packages    = checkconfig.Packages
	PackageDep  = checkconfig.PackageDep
	FactConf    = checkconfig.FactConf
	Task        = checkconfig.Task
	Expect      = checkconfig.Expect
	Accountless = checkconfig.Accountless
	GuardConf   = checkconfig.GuardConf
	LimitsConf  = checkconfig.LimitsConf
	Pick        = checkconfig.Pick
	PickRunner  = checkconfig.PickRunner
	PromptID    = checkconfig.PromptID
	HeadToHead  = checkconfig.HeadToHead
	PeerConf    = checkconfig.PeerConf
	CrawlConf   = checkconfig.CrawlConf
)

// LoadConfig reads and validates vendor.json (checkconfig.Decode and Validate), and its pick
// study's starter folder (validatePickRepo).
func LoadConfig(path string) (*Config, error) {
	b, err := configv2.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// A v2 config (sax.yaml) is read as its expansion, a v1 one as it is.
	var exp *configv2.Expansion
	var warns configv2.Diagnostics
	if b, exp, warns, err = configv2.Document(path, b); err != nil {
		return nil, err
	}
	// A config suite's vendor.json holds cases and the rest beside sax-check's own fields:
	// sax-check reads its own (docs/check/config-suites.md).
	var guardsLeft error
	if part, ok, err := saxconfig.VendorPart(b); ok && (err == nil || errors.Is(err, saxconfig.ErrConfigGuards)) {
		b, guardsLeft = part, err
	}
	cc, err := checkconfig.Decode(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c := &Config{Config: *cc, guardsLeft: guardsLeft, expansion: exp, v2Warnings: warns}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validatePickRepo(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.compileOutcomes(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// validatePickRepo refuses a pick.repo that isn't a folder in dir (vendor.json's), or that tells
// the agent which product is measured: a file or folder naming it, or a .git (srcscan.RepoLeaks).
func (c *Config) validatePickRepo(dir string) error {
	if c.Pick == nil || c.Pick.Repo == "" {
		return nil
	}
	// Only through a root on vendor.json's folder, and only through plain folders: a symbolic
	// link on the way would lead the scan (and the run's copy) outside it.
	rel := filepath.Clean(filepath.FromSlash(c.Pick.Repo))
	if filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("pick.repo: %s isn't a folder inside the config's folder", c.Pick.Repo)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("pick.repo: the config's folder: %w", err)
	}
	defer root.Close()
	segs := strings.Split(filepath.ToSlash(rel), "/")
	for i := range segs {
		at := strings.Join(segs[:i+1], "/")
		fi, err := root.Lstat(filepath.FromSlash(at))
		switch {
		case err == nil && fi.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("pick.repo: %s is a symbolic link; the starter folder is read only through plain folders", at)
		case err != nil || !fi.IsDir():
			return fmt.Errorf("pick.repo: %s isn't a folder", c.Pick.Repo)
		}
	}
	sub, err := root.OpenRoot(rel)
	if err != nil {
		return fmt.Errorf("pick.repo: %s isn't a folder", c.Pick.Repo)
	}
	defer sub.Close()
	leaks := srcscan.RepoLeaksIn(sub, srcscan.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, Ambiguous: c.Ambiguous})
	if len(leaks) > 0 {
		return fmt.Errorf("pick.repo: the starter folder would tell the agent what's measured: %s", strings.Join(leaks, "; "))
	}
	return nil
}

// formats is secret_formats and not_secrets as internal/detect reads them.
func (c *Config) formats() detect.Config {
	return detect.Config{Formats: c.SecretFormats, NotSecrets: c.NotSecrets}
}

func (c *Config) credName() string { return c.CredName() }

// apiHosts are the API's hosts: api.hosts, or api.base's host.
func (c *Config) apiHosts() []string {
	if c.API == nil {
		return nil
	}
	if len(c.API.Hosts) > 0 {
		return c.API.Hosts
	}
	u, _ := url.Parse(c.API.Base)
	return []string{u.Hostname()}
}

// hostDomains are the peer's domains that are whole hosts: a host and a path (shop.example/tax)
// names a part of a host the peer shares, so its host isn't the peer's.
func hostDomains(p PeerConf) []string {
	var out []string
	for _, d := range p.Domains {
		if d = strings.TrimSuffix(d, "/"); d != "" && !strings.Contains(d, "/") {
			out = append(out, d)
		}
	}
	return out
}

// probeHome is the page -with-peers starts a peer from: its home, else its first domain's
// ("https://shop.example/", "https://shop.example/tax"), else "" (a peer known only by name).
func probeHome(p PeerConf) string {
	if p.Home != "" || len(p.Domains) == 0 {
		return p.Home
	}
	d := strings.TrimSuffix(p.Domains[0], "/")
	if strings.Contains(d, "/") {
		return "https://" + d
	}
	return "https://" + d + "/"
}
