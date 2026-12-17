package saxcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// gateOptions is what env-precheck checks against.
type gateOptions struct {
	harnesses          []string
	runners            []checkconfig.PickRunner // pick.runners' pairs the pick step runs (nil without pick.runners)
	noTasks            bool                     // no task runs: with runners, a harness's own model and key aren't used
	mode               string                   // keyless or keyed
	suiteDir           string
	pick               bool
	docker             func(ctx context.Context, image, script string) (string, error) // runs script in image
	getenv             func(string) string
	accountless        bool
	explicit           bool              // -harness chose the harnesses (else the defaults whose key is set, or the flags name)
	keys               map[string]string // harness -> its key's variable, overriding the default
	classifierKey      string
	models             map[string]string // harness -> -model's, overriding sax.lock's and the default
	classifierProvider string            // -classifier-provider, overriding sax.lock's classifier and the default
	classifierModel    string            // -classifier-model, overriding sax.lock's classifier and the default
	// proxy builds the proxy the runs need, as a run builds it (nil: not checked).
	proxy func(ctx context.Context) error
}

// proxyTimeout bounds the gate's build of the proxy (a hung go or module fetch fails the gate).
const proxyTimeout = 5 * time.Minute

// toolScript prints "missing:<tool>" for each tool the sandbox lacks.
const toolScript = `for t in python3 node npm curl; do command -v "$t" >/dev/null 2>&1 || echo "missing:$t"; done; ` +
	`python3 -c 'import requests' >/dev/null 2>&1 || echo 'missing:python3 requests'`

// envPrecheck runs the gate. A fail blocks every agent run; the static probe still runs.
func envPrecheck(ctx context.Context, c *Config, o gateOptions) []Gate {
	var gs []Gate
	add := func(name, status, detail string) { gs = append(gs, Gate{Name: name, Status: status, Detail: detail}) }
	lock := readLock(o.suiteDir)

	// The harnesses' keys and prices.
	known := map[string]bool{}
	for _, h := range o.harnesses {
		if _, ok := harness.CLI(h); !ok {
			add("harness "+h, "fail", fmt.Sprintf("%q isn't an agent harness sax runs", h))
			continue
		}
		known[h] = true
		if o.noTasks && o.runners != nil {
			continue // only its pairs run on it: their rows below check their keys and prices
		}
		model := cmp.Or(o.models[h], lock.Harnesses[h].Model)
		keyEnv := harnessKeyEnv(h, o.models, o.keys, lock)
		if o.getenv(keyEnv) == "" {
			msg := fmt.Sprintf("%s isn't set: the %s runs need it (its value is never printed)", secrets.Shown(keyEnv), h)
			if keyEnv == "CODEX_API_KEY" {
				msg += fmt.Sprintf(" (or pass -harness-key-env %s=OPENAI_API_KEY)", h)
			}
			switch {
			case o.explicit && len(o.harnesses) > 1:
				msg += fmt.Sprintf("; pass -harness without %s to skip it", h)
			case !o.explicit:
				// A default harness kept because -harness-key-env or -model names it.
				msg += fmt.Sprintf("; set it, or remove %s's -harness-key-env and -model entries to skip it", h)
			}
			add("harness key "+h, "fail", msg)
		} else {
			add("harness key "+h, "pass", secrets.Shown(keyEnv)+" is set")
		}
		// Priced as the runner prices it (harness.Def.PriceName): OpenCode's and Pi's
		// provider/model under the model ID when the table names only that.
		d, _ := harness.Lookup(h)
		name := d.PriceName(model, price.Default())
		switch _, priced := price.Default()[name]; {
		case d.SelfPriced:
			add("pricing "+h, "pass", h+" reports its own cost")
		case name != "" && priced:
			add("pricing "+h, "pass", fmt.Sprintf("%s priced as %s", h, name))
		default:
			add("pricing "+h, "fail", fmt.Sprintf("no price for %s's model %s: its spend couldn't be counted against the cap", h, cmp.Or(harness.PriceModel(h, model), "(none named)")))
		}
		if pm := harness.PickModel(h, model); o.pick && o.runners == nil && pm != model && !d.SelfPriced {
			if _, priced := price.Default()[d.PriceName(pm, price.Default())]; !priced {
				add("pricing "+h+" pick", "fail", fmt.Sprintf("no price for %s's pick model %s: its pick runs' spend couldn't be counted against the cap", h, pm))
			}
		}
	}
	for _, r := range o.runners {
		d, ok := harness.Lookup(r.Harness)
		if !ok || !known[r.Harness] {
			continue // its harness's own row says what's wrong
		}
		at := "pick runner " + measure.RunnerLabel(r.Harness, r.Model)
		name := d.PriceName(r.Model, price.Default())
		switch _, priced := price.Default()[name]; {
		case d.SelfPriced:
			add("pricing "+at, "pass", r.Harness+" reports its own cost")
		case priced:
			add("pricing "+at, "pass", "priced as "+name)
		default:
			add("pricing "+at, "fail", fmt.Sprintf("no price for pick.runners' %s model %s: its pick runs' spend couldn't be counted against the cap; name a model sax prices", r.Harness, r.Model))
		}
		// A harness that runs several providers' models reads the pair's provider's key; with no
		// task runs, the harness's own key row is left out, so the pair's is checked here.
		kv := cmp.Or(o.keys[r.Harness], harness.KeyEnv(r.Harness, r.Model))
		if o.noTasks || kv != harnessKeyEnv(r.Harness, o.models, o.keys, lock) {
			if o.getenv(kv) == "" {
				add("harness key "+at, "fail", fmt.Sprintf("%s isn't set: the %s pick runs need it (its value is never printed)", secrets.Shown(kv), measure.RunnerLabel(r.Harness, r.Model)))
			} else {
				add("harness key "+at, "pass", secrets.Shown(kv)+" is set")
			}
		}
	}
	if o.pick {
		provider, _, err := validateClassifier(o.suiteDir, o.classifierProvider, o.classifierModel)
		if err != nil {
			add("pricing classifier", "fail", err.Error())
		}
		jk := cmp.Or(o.classifierKey, llm.DefaultKeyEnv(provider))
		if o.getenv(jk) == "" {
			msg := secrets.Shown(jk) + " isn't set: the pick study's classifier needs it"
			if provider == llm.Anthropic {
				msg += " (or pass -classifier-provider openai -classifier-model <model> with OPENAI_API_KEY, or -classifier-provider gemini -classifier-model <model> with GEMINI_API_KEY)"
			}
			add("classifier key", "fail", msg)
		}
	}

	credentialGates(c, o, add)

	// Docs hosts the config's guards would block.
	var blocked []string
	for _, p := range c.BlockedPages() {
		blocked = append(blocked, p.Message)
	}
	if len(blocked) > 0 {
		add("docs hosts", "fail", strings.Join(blocked, "; "))
	} else {
		add("docs hosts", "pass", "no guard blocks reading the docs or home page")
	}
	if !o.accountless {
		for _, t := range c.Tasks {
			if t.Accountless {
				add("accountless", "warn", fmt.Sprintf("task %s uses the accountless flow: not run without -allow-accountless (it makes real %s resources)", t.ID, c.Product))
			}
		}
	}

	// The sandbox's toolchain, per image.
	checkSandboxImages(ctx, o, lock, known, add)
	// The proxy, built as each run builds it: a broken go (a version manager's shim with no
	// version set) fails here, not in every run.
	if o.proxy != nil {
		ctx, cancel := context.WithTimeout(ctx, proxyTimeout)
		err := o.proxy(ctx)
		cancel()
		if err != nil {
			add("proxy build", "fail", "couldn't build sax's proxy, which every run needs: "+firstLines(err.Error(), 3))
		} else {
			add("proxy build", "pass", "sax's proxy builds")
		}
	}
	add("package registries", "pass", "checked by sax before each run's first turn (an unanswering registry makes the run incomplete, never the agent's fault)")
	return gs
}

func checkSandboxImages(ctx context.Context, o gateOptions, lock lockFile, known map[string]bool, add func(name, status, detail string)) {
	done := map[string]bool{}
	for _, h := range o.harnesses {
		if !known[h] {
			continue // failed above: it has no image
		}
		defImg := harness.DefaultsOf(h).Image
		img := cmp.Or(lock.Harnesses[h].Image, defImg)
		if done[img] {
			continue
		}
		done[img] = true
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		out, err := o.docker(cctx, img, toolScript)
		cancel()
		var missing []string
		for _, line := range strings.Split(out, "\n") {
			if m, ok := strings.CutPrefix(strings.TrimSpace(line), "missing:"); ok {
				missing = append(missing, m)
			}
		}
		switch {
		case err != nil:
			msg := "couldn't run the image: " + firstLine(err.Error()+" "+out)
			if strings.Contains(strings.ToLower(err.Error()+" "+out), "no such image") {
				if img == defImg {
					msg += fmt.Sprintf(" (build it with: make -C <sax>/images proxy-base %s)", h)
				} else {
					msg += fmt.Sprintf(" (image %s is pinned in sax.lock: build or load that tag on the selected Docker daemon, or update sax.lock)", img)
				}
			}
			add("sandbox "+img, "fail", msg)
		case len(missing) > 0:
			add("sandbox "+img, "fail", "the image lacks "+strings.Join(missing, ", ")+": agents' failures there would be the sandbox's, not the vendor's")
		default:
			add("sandbox "+img, "pass", "python3 (with requests), node, npm and curl are there")
		}
	}
}

// classifier is the pick classifier's provider and model as the pick step resolves them:
// cli.ResolveClassifier: -classifier-provider, else sax.lock's classifier provider (else
// Anthropic), and -classifier-model, else sax.lock's classifier model (for the same provider),
// else the provider's default classifier. sax.lock's judge never stands in for it.
func classifier(suiteDir, classifierProvider, classifierModel string) (provider, model string) {
	c := cli.ResolveClassifier(suiteDir, cli.ClassifierChoice{Provider: classifierProvider, Model: classifierModel})
	return c.Provider, c.Model
}

// validateClassifier checks the resolved pick classifier once for both offline estimates
// (refuseBeforeProbe) and paid precheck (envPrecheck): the provider must resolve to a model,
// that model must match the provider, and the model must have a price in sax's table.
func validateClassifier(suiteDir, classifierProvider, classifierModel string) (provider, model string, err error) {
	provider, model = classifier(suiteDir, classifierProvider, classifierModel)
	if model == "" {
		src := "sax.lock's classifier.provider"
		if classifierProvider != "" {
			src = "-classifier-provider"
		}
		return provider, model, fmt.Errorf("%s %s has no default model: pass -classifier-model <model>", src, provider)
	}
	if p, _ := llm.ProviderOf(model); p != "" && p != provider {
		src := "sax.lock's classifier.model"
		if classifierModel != "" {
			src = "-classifier-model"
		}
		return provider, model, fmt.Errorf("%s %s is one of %s's models, but the pick classifier's provider is %s (-classifier-provider, else sax.lock's classifier.provider, else anthropic)", src, model, p, provider)
	}
	if _, ok := price.Default()[model]; !ok {
		return provider, model, fmt.Errorf("no price for the pick classifier's model %s: its spend couldn't be counted against the cap", model)
	}
	return provider, model, nil
}

// firstLines is s's first n non-empty lines, joined by " / ".
func firstLines(s string, n int) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && len(out) < n {
			out = append(out, l)
		}
	}
	return strings.Join(out, " / ")
}

// gateFailed reports whether any gate item failed.
func gateFailed(gs []Gate) bool {
	for _, g := range gs {
		if g.Status == "fail" {
			return true
		}
	}
	return false
}

// dockerRun runs script in image with no network and no implicit registry pull, as the sandbox's
// user would see its tools.
func dockerRun(ctx context.Context, image, script string) (string, error) {
	rt, err := sandbox.RuntimeArgs(ctx)
	if err != nil {
		return "", err
	}
	args := append(append([]string{"run", "--rm", "--pull", "never"}, rt...), "--network", "none", "--entrypoint", "sh", image, "-c", script)
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return string(out), err
}

// lockFile is the part of sax.lock env-precheck reads.
type lockFile struct {
	Harnesses map[string]struct{ Image, Model string } `json:"harnesses"`
}

func readLock(dir string) lockFile {
	var l lockFile
	if b, err := os.ReadFile(filepath.Join(dir, "sax.lock")); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	if l.Harnesses == nil {
		l.Harnesses = map[string]struct{ Image, Model string }{}
	}
	return l
}

// keyPrefixOf is the key's type prefix, as the shared report shows it: key_prefix, or the
// example up to its first _ or - ("sk_", never more of a key someone pasted as the example), or
// its first three characters.
func keyPrefixOf(c *Config) string {
	if c.Credential.KeyPrefix != "" {
		return c.Credential.KeyPrefix
	}
	ex := c.Credential.Example
	if i := strings.IndexAny(ex, "_-"); i > 0 && i < 16 {
		return ex[:i+1]
	}
	r := []rune(ex)
	return string(r[:min(len(r), 3)])
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// credentialGates are envPrecheck's gates on the case's key: its placeholder's shape in a keyless run,
// and in a keyed run whether its secret is set and, for a key in a variable, a structured start its
// stand-in would randomize (naming the variable, never the value).
func credentialGates(c *Config, o gateOptions, add func(name, status, detail string)) {
	// The key's placeholder.
	if cr := c.Credential; cr != nil && o.mode == modeKeyless {
		switch {
		case cr.Example != "" || cr.KeyPrefix != "":
			add("placeholder", "pass", fmt.Sprintf("the placeholder in %s keeps the key's shape (%s…)", cr.Env, keyPrefixOf(c)))
		default:
			add("placeholder", "warn", "credential has no key_prefix or example: the placeholder takes a generic shape, and an SDK that checks a key's format may complain about it rather than the vendor")
		}
	}
	if cr := c.Credential; cr != nil && o.mode == modeKeyed {
		switch {
		case cr.Secret == "":
			add("keyed secret", "fail", "-keyed needs credential.secret (a variable name or a secret reference)")
		case checkconfig.IsEnvName(cr.Secret) && o.getenv(cr.Secret) == "":
			add("keyed secret", "fail", secrets.Shown(cr.Secret)+" isn't set")
		default:
			add("keyed secret", "pass", "the key's reference is set (read by sax, never printed)")
			// A key in a variable is read here for its shape alone: a structured start its stand-in
			// would randomize is warned about, naming the variable, never the value.
			if checkconfig.IsEnvName(cr.Secret) {
				for _, w := range checkconfig.StandInShapeWarning(secrets.Shown(cr.Secret), o.getenv(cr.Secret), cr.KeyPrefix, false) {
					add("placeholder", "warn", w)
				}
			}
		}
	}
}
