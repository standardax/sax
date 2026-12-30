package saxcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// LiveNotice is what sax-check states before a command uses a credential marked live (real money
// or real data): the credentials, the MCP servers they authenticate and the guards, in the
// manifest's words, and the cap. Code ties a command's -live-notice to a notice sax-check printed
// for the same facts in an earlier command's output (the estimate's, a refusal's or
// `sax-check live-notice`'s): a command carrying -allow-live runs only with the code of its own
// facts, so it never uses a live key the person wasn't shown, or under a cap they weren't shown.
// The code is no secret and no authentication: anyone with the facts can compute it.
type LiveNotice struct {
	Code  string   `json:"code"`
	Facts []string `json:"facts"`
	// MaxUSD is the command's -max-usd (its default when not given); Spends is false for
	// validate -live, which runs no agent.
	MaxUSD float64 `json:"max_usd"`
	Spends bool    `json:"spends"`
	Text   string  `json:"text"`
}

// liveNoticeOf is the notice for suite s run under cap maxUSD, or false when no case that runs
// uses a Live credential.
func liveNoticeOf(s *sax.Suite, maxUSD float64, spends bool) (LiveNotice, bool) {
	facts := saxhook.LiveFacts(s)
	if len(facts) == 0 {
		return LiveNotice{}, false
	}
	cents := int64(math.Round(maxUSD * 100))
	if !spends {
		cents = 0
	}
	h := sha256.New()
	fmt.Fprintf(h, "sax-check live notice 1\nspends %t\ncents %d\n", spends, cents)
	for _, f := range facts {
		fmt.Fprintln(h, f)
	}
	n := LiveNotice{Code: hex.EncodeToString(h.Sum(nil))[:8], Facts: facts, MaxUSD: float64(cents) / 100, Spends: spends}
	n.Text = n.text(false)
	return n, true
}

// text is the notice in words: what the command would use and how it runs (running false), or
// what it is using as it starts (running true).
func (n LiveNotice) text(running bool) string {
	var b strings.Builder
	if running {
		fmt.Fprintf(&b, "sax-check: LIVE KEY NOTICE %s: this command uses credentials marked live (real money or real data):\n", n.Code)
	} else {
		b.WriteString("sax-check: LIVE KEY NOTICE: this command would use credentials marked live (real money or real data):\n")
	}
	for _, f := range n.Facts {
		b.WriteString("  " + f + "\n")
	}
	if n.Spends {
		fmt.Fprintf(&b, "  model spend cap: $%.2f (-max-usd); it doesn't cap what the key spends at the vendor\n", n.MaxUSD)
	} else {
		b.WriteString("  no agent runs: validate -live runs each case's Reference against the real product\n")
	}
	if !running {
		fmt.Fprintf(&b, "It runs only with -allow-live -live-notice %s. Another credential, host, guard or cap needs a new notice.\n", n.Code)
	}
	return b.String()
}

// checkLive is the live-key guard for a command that would use n (ok: some credential is live):
// with -allow-live (allow) it needs -live-notice given as n's code, else exit 2 with the notice.
// Without -allow-live, refuse (exit 2 with the notice) when the command can't run without it, or
// print the notice when it's an estimate. A refusal's record (refusal.KindLiveNotice) is written
// when SAX_REFUSAL_FILE is set. A command that goes on with -allow-live prints
// n.text(true) as it starts (its caller).
func checkLive(n LiveNotice, ok, allow bool, given string, refuse, estimate bool, stderr io.Writer) int {
	var said string
	switch {
	case !ok:
		return 0
	case allow && given == "":
		said = fmt.Sprintf("sax-check: -allow-live needs -live-notice %s: the notice below, for this command's credentials, guards and cap\n", n.Code)
	case allow && given != n.Code:
		said = fmt.Sprintf("sax-check: -live-notice %q isn't this command's: its credentials, guards or cap differ from the notice it came from; this command's notice is below\n", given)
	case allow:
		return 0
	case estimate:
		fmt.Fprint(stderr, n.Text)
		writeLiveKey(n)
		return 0
	case refuse:
		said = "sax-check: a credential is marked live: this command needs -allow-live, the person's own permission, and -live-notice\n"
	default:
		return 0
	}
	said += n.Text
	fmt.Fprint(stderr, said)
	// The record carries what was printed, the code with it, as the person reads it there.
	measure.WriteRefusal(refusal.Record{Kind: refusal.KindLiveNotice, Code: "R-LIVE", Notice: said, NoticeHash: n.Code,
		RequiredFlags: []string{"-allow-live", "-live-notice <code>"}, Codes: []string{n.Code}})
	return 2
}

// writeLiveKey records the live key an estimate's plan would use (outrec.KindKey, only when
// SAX_OUTPUT_RECORDS is set): its credentials by name, as the notice states them, never a value.
func writeLiveKey(n LiveNotice) {
	var refs []string
	for _, f := range n.Facts {
		if r, ok := strings.CutPrefix(f, "credential "); ok {
			refs = append(refs, r)
		}
	}
	measure.WriteRecord(outrec.Record{Kind: outrec.KindKey, Key: &outrec.Key{Ref: strings.Join(refs, "; "), Class: "live", LiveNotice: true}})
}

// suiteLive is the live-key guard for a command forwarded to sax.Main on suite s (sax-check
// suite's, and sax-check's own steps): it takes -live-notice out of args and checks -allow-live
// against it (checkLive). refuse: every case uses the live credential (vendor.json's), so a run
// without -allow-live can't run. l is the command's line as its parse reads it (cmdLine): a flag
// is read where the command reads it, never in a value's place; it returns the command's
// arguments without -live-notice, sax-check's own.
func suiteLive(s *sax.Suite, l cmdLine, refuse bool, stderr io.Writer) ([]string, int) {
	cmdName, args := l.name, l.args
	given, has, err := l.single("live-notice")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return args, 2
	}
	args = l.without("live-notice")
	allow, _, err := l.boolean("allow-live")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return args, 2
	}
	if has && !allow {
		fmt.Fprintln(stderr, "-live-notice goes with -allow-live")
		return args, 2
	}
	if has && given == "" {
		given = "-" // given empty: never a code
	}
	live, _, err := l.boolean("live")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return args, 2
	}
	var maxUSD float64
	switch {
	case cmdName == "run" || cmdName == "fix":
		maxUSD = suiteDefaultBudgetUSD
		if raw, ok, err := l.single("max-usd"); err != nil {
			fmt.Fprintln(stderr, err)
			return args, 2
		} else if ok {
			if maxUSD, err = strconv.ParseFloat(raw, 64); err != nil || !(maxUSD >= 0) || math.IsInf(maxUSD, 1) {
				fmt.Fprintf(stderr, "-max-usd %q: want 0 or a positive number of US dollars\n", raw)
				return args, 2
			}
		}
	case cmdName == "validate" && live, cmdName == "record": // a reference in the agent's place: validate -live's notice
	default:
		return args, 0 // uses no key: -allow-live means nothing to it
	}
	n, ok := liveNoticeOf(s, maxUSD, cmdName != "validate" && cmdName != "record")
	estimate := l.on("estimate-only") || l.help
	if code := checkLive(n, ok, allow, given, refuse && cmdName != "validate", estimate, stderr); code != 0 {
		return args, code
	}
	if ok && allow && !estimate {
		fmt.Fprint(stderr, n.text(true))
	}
	return args, 0
}

// liveNoticeFlagSet builds sax-check live-notice's flag set.
func liveNoticeFlagSet(config, mode *string, maxUSD *float64, validate, asJSON *bool) *flag.FlagSet {
	fs := flag.NewFlagSet("sax-check live-notice", flag.ContinueOnError)
	fs.StringVar(config, "config", "", "vendor.json (docs/check/config.md)")
	fs.StringVar(mode, "mode", modeKeyed, "keyed (sax-check -keyed, and sax-check suite -mode keyed) or cases (a config suite's cases)")
	fs.Float64Var(maxUSD, "max-usd", suiteDefaultBudgetUSD, "the command's -max-usd")
	fs.BoolVar(validate, "validate", false, "the notice of validate -live, which runs no agent")
	fs.BoolVar(asJSON, "json", false, "print the notice as JSON ({} when no credential is live)")
	return fs
}

// runLiveNoticeCmd prints the live-key notice a command would need, offline and free:
//
//	sax-check live-notice -config vendor.json [-mode keyed|cases] [-max-usd 10] [-validate] [-json]
func runLiveNoticeCmd(args []string, stdout, stderr io.Writer) int {
	var configVal, modeVal string
	var maxUSDVal float64
	var validateVal, asJSONVal bool
	fs := liveNoticeFlagSet(&configVal, &modeVal, &maxUSDVal, &validateVal, &asJSONVal)
	fs.SetOutput(stderr)
	config, mode, maxUSD, validate, asJSON := &configVal, &modeVal, &maxUSDVal, &validateVal, &asJSONVal
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if *config == "" || fs.NArg() > 0 || (*mode != modeKeyed && *mode != modeCases) {
		fmt.Fprintln(stderr, "usage: sax config live-notice -config vendor.json [-mode keyed|cases] [-max-usd 10] [-validate] [-json]")
		return 2
	}
	if !(*maxUSD >= 0) || math.IsInf(*maxUSD, 1) {
		fmt.Fprintln(stderr, "-max-usd must be 0 or a positive number of US dollars")
		return 2
	}
	s, err := liveSuite(*config, *mode)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	n, ok := liveNoticeOf(s, *maxUSD, !*validate)
	if *asJSON {
		var v any = struct{}{}
		if ok {
			v = n
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if !ok {
		fmt.Fprintln(stdout, "sax-check: no credential marked live: no -live-notice needed")
		return 0
	}
	fmt.Fprint(stdout, n.Text)
	return 0
}

// liveSuite is the suite a command on configPath runs in mode keyed or cases, for its notice.
func liveSuite(configPath, mode string) (*sax.Suite, error) {
	if mode == modeCases {
		c, err := saxconfig.Open(configPath, nil)
		if err != nil {
			return nil, err
		}
		return c.Suite, nil
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	if c.guardsLeft != nil {
		// A keyed run refuses these guards' config: a notice for it would name no guards.
		return nil, c.guardsLeft
	}
	c.DropExpired(time.Now())
	return keyedSuite(c, configPath), nil
}

// keyedSuite is vendor.json's keyed suite, as sax-check -keyed and sax-check suite -mode keyed
// lower it (the notice reads only its cases' worlds, never the suite folder).
func keyedSuite(c *Config, configPath string) *sax.Suite {
	return buildSuite(c, filepath.Dir(configPath), ".", modeKeyed)
}

// stepLiveNotice is -live-notice for sax-check's own keyed step under -allow-live: the code of
// what's left of the cap, which the step checks again (runSuite) against vendor.json as it reads
// it then, so a vendor.json changed since this command's notice refuses there.
func stepLiveNotice(c *Config, o options, mode string, left float64) []string {
	if mode != modeKeyed || !o.live {
		return nil
	}
	if n, ok := liveNoticeOf(keyedSuite(c, o.config), left, true); ok {
		return []string{"-live-notice", n.Code}
	}
	return nil
}
