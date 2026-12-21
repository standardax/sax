// Package spendplan is a plan's spend cap: one number a person sets for several sax and sax-check
// commands (-plan <file>, created with -plan-usd), so they aren't asked for a cap on each. The
// plan file records what it was approved for (the config, the price table, the agents' models,
// the judge and the classifier) and what each command held and spent; a command under it is
// capped at what's left, and refused when anything the person approved changed. It's a guardrail
// and a ledger on one machine, not a boundary against a program that edits the file: whoever can
// run sax can delete it.
package spendplan

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/lock"
)

// Version is the plan file's format.
const Version = 1

// Identity is what a command under a plan runs: what the plan was approved for, compared on each
// command. Agents are "harness=model" pairs, each model as its runs resolve it; Judge and
// Classifier are the judge's and the classifier's flags as given ("" for the default), Used
// only when the command has one.
type Identity struct {
	Config     string   `json:"config"`           // the config's identity (a hash)
	Prices     string   `json:"prices"`           // the -prices file's hash, "" for none
	Agents     []string `json:"agents,omitempty"` // harness=model pairs
	Judge      *string  `json:"judge,omitempty"`  // nil: the command has no judge
	Classifier *string  `json:"classifier,omitempty"`
}

// Command is one command's entry: what it held while it ran, and what it spent once it ended.
type Command struct {
	ID      string     `json:"id"`
	Summary string     `json:"summary"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Held    float64    `json:"held_usd"`
	Spent   float64    `json:"spent_usd"`
	// Unknown: part of its spend is unknown (a model with no price, a run that couldn't be saved,
	// a command that ended abnormally): every later command is refused.
	Unknown string `json:"unknown,omitempty"`
	PID     int    `json:"pid"`
	Host    string `json:"host,omitempty"`
}

// Plan is the plan file.
type Plan struct {
	Version  int       `json:"version"`
	USD      float64   `json:"usd"`
	Created  time.Time `json:"created"`
	Identity Identity  `json:"approved_for"`
	Commands []Command `json:"commands"`
}

// Spent is what the plan's ended commands spent plus what its running ones hold: a command that
// never ended (killed) keeps its hold, counted as spent.
func (p *Plan) Spent() float64 {
	t := 0.0
	for _, c := range p.Commands {
		if c.Ended == nil {
			t += c.Held
		} else {
			t += c.Spent
		}
	}
	return t
}

// Left is what's left of the plan's number, never below 0.
func (p *Plan) Left() float64 { return max(p.USD-p.Spent(), 0) }

// unknown is why the plan's spend is unknown, "" when it's known.
func (p *Plan) unknown() string {
	for _, c := range p.Commands {
		if c.Unknown != "" {
			return c.Unknown
		}
	}
	return ""
}

// Line is the plan in a line: "plan sax/runs/plan.json: $2.10 of $6.00 spent, $3.90 left",
// with what running (or killed) commands hold.
func (p *Plan) Line(path string) string {
	line := fmt.Sprintf("plan %s: $%.2f of $%.2f spent, $%.2f left", path, p.Spent(), p.USD, p.Left())
	held, n := 0.0, 0
	for _, c := range p.Commands {
		if c.Ended == nil {
			held += c.Held
			n++
		}
	}
	if n > 0 {
		line += fmt.Sprintf(" ($%.2f of it held by %d command(s) running, or killed before they ended)", held, n)
	}
	if u := p.unknown(); u != "" {
		line += "; its spend is unknown: " + u
	}
	return line
}

// Refused is a plan's refusal before anything ran: Cap is true when it's the plan's number (exit
// 3, as a cap's refusal), false for a hard stop (exit 2): something the person approved changed.
type Refused struct {
	Cap bool
	Msg string
}

func (e *Refused) Error() string { return e.Msg }

func hardStop(format string, args ...any) error {
	return &Refused{Msg: fmt.Sprintf(format, args...) + ": the person decides, not sax; ask them, then start a new plan (a new file) if they agree"}
}

// read reads the plan at path: nil when there's none. A file that isn't a plan, a symlink, or
// one with a negative or non-finite number is refused.
func read(path string) (*Plan, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("-plan %s isn't a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p Plan
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("-plan %s isn't a plan file: %w", path, err)
	}
	if p.Version != Version || !(p.USD > 0) || math.IsInf(p.USD, 0) {
		return nil, fmt.Errorf("-plan %s isn't a plan file of this sax (version %d, $%v)", path, p.Version, p.USD)
	}
	for _, c := range p.Commands {
		if !(c.Held >= 0) || !(c.Spent >= 0) || math.IsInf(c.Held+c.Spent, 0) {
			return nil, fmt.Errorf("-plan %s: a command's spend isn't a number of dollars", path)
		}
	}
	return &p, nil
}

// write writes p to path atomically (a new file in its folder, synced, then renamed over it), 0600.
func write(path string, p *Plan) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".plan-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after the rename; left by an error
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// locked runs f holding the plan's lock (a machine-wide file lock on its absolute path), waiting
// up to a minute for another command to let it go.
func locked(ctx context.Context, path string, f func() error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	release, err := lock.Local{}.Acquire(ctx, []string{"spendplan:" + abs})
	if err != nil {
		return fmt.Errorf("-plan %s: its lock: %w", path, err)
	}
	defer release()
	return f()
}

// Request is a command asking to run under a plan.
type Request struct {
	Path    string
	Create  float64 // -plan-usd: the plan's number, to create it; 0 for an existing plan
	ID      Identity
	Summary string
	MaxUSD  float64 // the command's own -max-usd, 0 for none: its cap is the lower of it and what's left
}

// check is why req can't run under p (nil when it can), its cap when it can.
func check(p *Plan, req Request) (float64, error) {
	if u := p.unknown(); u != "" {
		return 0, hardStop("the plan's spend is unknown (%s), so what's left can't be counted", u)
	}
	a, b := p.Identity, req.ID
	if a.Config != b.Config {
		return 0, hardStop("the config changed since the plan was approved (vendor.json, the suite or sax.lock)")
	}
	if a.Prices != b.Prices {
		return 0, hardStop("the price table (-prices) differs from the plan's")
	}
	for _, ag := range b.Agents {
		if !slices.Contains(a.Agents, ag) {
			return 0, hardStop("this command runs %s, a harness and model the plan wasn't approved for (it was for %s)", ag, strings.Join(a.Agents, ", "))
		}
	}
	for _, r := range []struct {
		name       string
		plan, this *string
	}{{"judge", a.Judge, b.Judge}, {"classifier", a.Classifier, b.Classifier}} {
		switch {
		case r.this == nil:
		case r.plan == nil && *r.this != "":
			return 0, hardStop("this command chooses a %s model (%s) the plan wasn't approved for", r.name, *r.this)
		case r.plan != nil && *r.plan != *r.this:
			return 0, hardStop("this command's %s (%q) differs from the plan's (%q)", r.name, *r.this, *r.plan)
		}
	}
	left := p.Left()
	if left < 0.01 {
		return 0, &Refused{Cap: true, Msg: fmt.Sprintf("the plan's $%.2f is spent or held (%s): a new number is the person's to give, as a new plan", p.USD, p.Line(""))}
	}
	if req.MaxUSD > 0 {
		left = min(left, req.MaxUSD)
	}
	return math.Floor(left*100) / 100, nil
}

// planOf is the plan req runs under, as it is now: the file's, or a new one for -plan-usd (not
// yet written). An existing plan given -plan-usd, or none without it, is refused.
func planOf(req Request) (*Plan, error) {
	p, err := read(req.Path)
	switch {
	case err != nil:
		return nil, err
	case p != nil && req.Create > 0:
		return nil, hardStop("-plan %s already holds a plan for $%.2f: -plan-usd only creates one, and a new number is a new plan", req.Path, p.USD)
	case p == nil && req.Create <= 0:
		return nil, fmt.Errorf("-plan %s doesn't exist: create it with -plan-usd <the person's number>", req.Path)
	case p == nil:
		if !(req.Create > 0) || math.IsInf(req.Create, 0) {
			return nil, fmt.Errorf("-plan-usd %v: want a number of US dollars over 0", req.Create)
		}
		id := req.ID
		if id.Judge == nil {
			id.Judge = new(string) // the default, adopted by later commands that judge
		}
		if id.Classifier == nil {
			id.Classifier = new(string)
		}
		return &Plan{Version: Version, USD: req.Create, Created: time.Now().UTC(), Identity: id}, nil
	}
	return p, nil
}

// Peek is what req may spend under its plan (the lower of what's left and its -max-usd), and the
// plan's line, or why it's refused. It writes nothing: a command that's then refused for its
// estimate leaves no trace.
func Peek(ctx context.Context, req Request) (capUSD float64, line string, err error) {
	err = locked(ctx, req.Path, func() error {
		p, err := planOf(req)
		if err != nil {
			return err
		}
		capUSD, err = check(p, req)
		line = p.Line(req.Path)
		return err
	})
	return capUSD, line, err
}

// Hold is a command's claim on its plan, from Reserve until Settle.
type Hold struct {
	path, id string
	USD      float64 // what it holds: the command's cap, exactly (Reserve refuses a cap over what's left)
}

// Reserve checks req against its plan again, under its lock, and records capUSD as held by the
// command, creating the plan file for -plan-usd. capUSD is the cap Peek gave the command, the one it
// runs with: the hold is always exactly that cap (S3-SA3-1). est is the command's estimate: refused
// when it's over what's left now; and a cap over what's left now (another command took some of the
// plan since Peek) is refused too, so a command never runs with more than it holds. Both refusals
// hold nothing: run the command again for what's left.
func Reserve(ctx context.Context, req Request, capUSD, est float64) (*Hold, error) {
	var h *Hold
	err := locked(ctx, req.Path, func() error {
		p, err := planOf(req)
		if err != nil {
			return err
		}
		left, err := check(p, req)
		if err != nil {
			return err
		}
		if est > left+1e-9 {
			return &Refused{Cap: true, Msg: fmt.Sprintf("the estimate, about $%.2f, is over what's left of the plan, $%.2f", est, left)}
		}
		if left+1e-9 < capUSD {
			return &Refused{Cap: true, Msg: fmt.Sprintf("what's left of the plan, $%.2f, is now under this command's cap, $%.2f (another command on the plan started meanwhile); nothing ran or was held: run it again to use what's left", left, capUSD)}
		}
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		host, _ := os.Hostname()
		h = &Hold{path: req.Path, id: hex.EncodeToString(b), USD: capUSD}
		p.Commands = append(p.Commands, Command{ID: h.id, Summary: req.Summary, Started: time.Now().UTC(), Held: h.USD, PID: os.Getpid(), Host: host})
		return write(req.Path, p)
	})
	return h, err
}

// Settle records what the command spent in place of what it held; unknown says why part of its
// spend is unknown ("" when it's known), which refuses every later command. It locks with a
// context of its own, so an interrupted command still settles.
func (h *Hold) Settle(spent float64, unknown string) (line string, err error) {
	if h == nil {
		return "", nil
	}
	err = locked(context.Background(), h.path, func() error {
		p, err := read(h.path)
		if err != nil || p == nil {
			return cmpErr(err, fmt.Errorf("-plan %s is gone: this command's spend ($%.2f) wasn't recorded", h.path, spent))
		}
		for i := range p.Commands {
			if c := &p.Commands[i]; c.ID == h.id && c.Ended == nil {
				now := time.Now().UTC()
				c.Ended, c.Spent, c.Unknown = &now, max(spent, 0), unknown
				if err := write(h.path, p); err != nil {
					return err
				}
				line = p.Line(h.path)
				return nil
			}
		}
		return fmt.Errorf("-plan %s no longer lists this command: its spend ($%.2f) wasn't recorded", h.path, spent)
	})
	return line, err
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
