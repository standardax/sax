package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/suite"
)

// A class: test key that looks live (secrets.LiveShaped) is a mistake sax asks about before any
// request is sent with it: "Did you mean live?" A person answers on the terminal; with no one to
// answer (CI, a coding agent), the command stops (exit 2) and names what answers it: require_prefix
// in the config, the key's test prefix, which every run then checks the key against (a part
// with a require_prefix is never asked about). No flag answers it. Nothing said ever holds the
// key or any part of it.

// TestKeys is one invocation's answers, by credential, part and reference: each is asked once,
// however many runs use it.
type TestKeys struct {
	mu   sync.Mutex
	done map[string]error // nil: carry on as a test key; else the refusal
	// answered are answeredMark's of the keys a person answered "test" for, a parent sax
	// process's (TestKeysAnsweredEnv) among them.
	answered []string
	// Ask asks question and returns the answer typed, ok false when no person can answer (nil:
	// the terminal, when interactive). The answer is never echoed.
	Ask func(question string) (answer string, ok bool)
	// Stderr is where the note after a "test" answer goes (nil: os.Stderr).
	Stderr io.Writer
	// Resolve reads references' values (nil: secrets.Default()).
	Resolve func(ctx context.Context, refs []string) (map[string]string, error)
}

// NewTestKeys is an invocation's check, asking on the terminal when a person can answer.
func NewTestKeys() *TestKeys { return &TestKeys{} }

// liveShapedRefusal is the refusal for a class: test key that looks live (exit 2).
func liveShapedRefusal(name, part, shown, said string) error {
	what := fmt.Sprintf("credential %s", name)
	if part != "" && part != "key" {
		what += " part " + part
	}
	return &measure.Refused{Err: fmt.Errorf("%s (%s) looks like a live key, but the config says it's a test key (class: test). %s", what, shown, said)}
}

const (
	noAnswerSaid = "No one can answer here: if it's a test key, set require_prefix in the config to the start its test keys share (sk_test_, say), which every run then checks it against, and sax doesn't ask; if it's live, mark it live (class: live; in a vendor.json, \"live\": true) and run with -allow-live"
	liveSaid     = "You said it's live: mark it live in the config (class: live; in a vendor.json, \"live\": true); its runs then need -allow-live and the live-key notice"
	testNote     = "sax: carrying on with credential %s (%s) as a test key. To not be asked again, set require_prefix in the config to the start its test keys share (sk_test_, say)\n"
)

// KeyUse is one credential part a run reads: the credential's name, the part and its reference.
type KeyUse struct{ Name, Part, Ref string }

// Check asks about every class: test credential part the cases ids use whose value looks live
// and has no require_prefix, before anything is sent: the cases skipped, a pick study's, and live
// credentials (refused, or allowed with -allow-live) are left out. keyless runs use no real key. It
// returns the first refusal (a measure.Refused: exit 2), nil to carry on.
func (t *TestKeys) Check(ctx context.Context, s *suite.Suite, ids []string, keyless bool) error {
	if t == nil || keyless || s == nil {
		return nil
	}
	var uses []KeyUse
	for _, id := range ids {
		c := s.Case(id)
		if c == nil || c.Skip != "" {
			continue
		}
		for _, cr := range c.Credentials {
			if cr.Flow == runner.FlowMCPOAuth || slices.Contains(c.Live, cr.Name) {
				continue // an OAuth bundle isn't a key; a live credential is the live notice's
			}
			for _, part := range slices.Sorted(maps.Keys(cr.Secrets)) {
				if ref := cr.Secrets[part]; ref != "" && cr.RequirePrefix[part] == "" {
					uses = append(uses, KeyUse{cr.Name, part, ref})
				}
			}
		}
	}
	return t.CheckUses(ctx, uses)
}

// CheckUses is Check over class: test credential parts with no require_prefix, as the caller
// found them (sax-check's legacy vendor.json key, before its preflight).
func (t *TestKeys) CheckUses(ctx context.Context, uses []KeyUse) error {
	if t == nil || len(uses) == 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done == nil {
		t.done = map[string]error{}
		// A parent sax process's person already answered "test" for these (TestKeysAnsweredEnv).
		for _, np := range strings.Split(os.Getenv(TestKeysAnsweredEnv), ",") {
			if np != "" {
				t.answered = append(t.answered, np)
			}
		}
	}
	var todo []string
	for _, u := range uses {
		if _, ok := t.done[u.key()]; !ok {
			todo = append(todo, u.Ref)
		}
	}
	vals := t.values(ctx, todo)
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, u := range uses {
		k := u.key()
		if err, ok := t.done[k]; ok {
			if err != nil {
				return err
			}
			continue
		}
		v, ok := vals[u.Ref]
		if !ok && secrets.Scheme(u.Ref) == "" && secrets.Check(u.Ref) == nil {
			// An unset variable: the run's own read refuses it ("is not set"). Nothing is
			// remembered, so a later check (each run's) reads it again.
			continue
		}
		if !ok {
			// A secret manager's or a file's that couldn't be read now (a timeout), or a reference
			// sax refuses: the run's own read might succeed, unchecked, so nothing runs on it.
			return &measure.Refused{Err: fmt.Errorf("credential %s (%s): it couldn't be read to check whether it looks like a live key; nothing was sent with it: try again", u.Name, secrets.Shown(u.Ref))}
		}
		if !secrets.LiveShaped(v) || slices.Contains(t.answered, answeredMark(u, v)) {
			t.done[k] = nil // not shaped live, or answered: nothing to ask
			continue
		}
		t.done[k] = t.ask(u.Name, u.Part, secrets.Shown(u.Ref))
		if t.done[k] != nil {
			return t.done[k]
		}
		t.answered = append(t.answered, answeredMark(u, v))
	}
	return nil
}

func (u KeyUse) key() string { return u.Name + "\x00" + u.Part + "\x00" + u.Ref }

// TestKeysAnsweredEnv, set by sax-check for the sax processes it starts, holds the marks
// (answeredMark, comma-separated) of the keys a person answered "test" for in sax-check: those
// processes don't ask again. A mark is a digest bound to the credential, the part and the key's
// own value: it answers only for that key, it can't be written without reading the key, and it
// doesn't reveal it. Only sax sets it, after a person's answer; nothing documents it as a way to
// answer.
const TestKeysAnsweredEnv = "SAX_TEST_KEYS_ANSWERED"

// answeredMark is u's mark with value v: a SHA-256 of the credential, part and value.
func answeredMark(u KeyUse, v string) string {
	sum := sha256.Sum256([]byte("sax: a person answered test\x00" + u.Name + "\x00" + u.Part + "\x00" + strings.TrimSpace(v)))
	return hex.EncodeToString(sum[:])
}

// Answered is TestKeysAnsweredEnv's value: the marks of the keys a person answered "test" for (none: "").
func (t *TestKeys) Answered() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.answered, ",")
}

// values reads refs, each scheme's in one batch; a batch that fails is read again one reference
// at a time, so one broken reference never leaves another's key unchecked. What can't be read is
// left out (and its error, which may hold what it read, dropped).
func (t *TestKeys) values(ctx context.Context, refs []string) map[string]string {
	resolve := t.Resolve
	if resolve == nil {
		resolve = secrets.Default().Resolve
	}
	out := map[string]string{}
	byScheme := map[string][]string{}
	for _, ref := range refs {
		if secrets.Check(ref) == nil {
			byScheme[secrets.Scheme(ref)] = append(byScheme[secrets.Scheme(ref)], ref)
		}
	}
	for _, sc := range slices.Sorted(maps.Keys(byScheme)) {
		batch := byScheme[sc]
		m, err := resolve(ctx, batch)
		if err != nil {
			m = map[string]string{}
			for _, ref := range batch {
				if ctx.Err() != nil {
					return out
				}
				if one, err := resolve(ctx, []string{ref}); err == nil {
					m[ref] = one[ref]
				}
			}
		}
		for ref, v := range m {
			if v != "" {
				out[ref] = v
			}
		}
	}
	// A variable is read as it's set, whatever the resolver said: only an unset one is missing.
	for _, ref := range byScheme[""] {
		if v := strings.TrimSpace(os.Getenv(ref)); out[ref] == "" && v != "" {
			out[ref] = v
		}
	}
	return out
}

// ask puts the question to a person, or refuses when no one can answer.
func (t *TestKeys) ask(name, part, shown string) error {
	what := "credential " + name
	if part != "" && part != "key" {
		what += " part " + part
	}
	w := t.Stderr
	if w == nil {
		w = os.Stderr
	}
	ask := t.Ask
	if ask == nil {
		ask = func(q string) (string, bool) { return askLiveOrTest(w, q) }
	}
	a, ok := ask(fmt.Sprintf("sax: %s (%s): this key looks live, but the config says it's a test key (class: test). Did you mean live? [live/test]: ", what, shown))
	if !ok {
		return liveShapedRefusal(name, part, shown, noAnswerSaid)
	}
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "test", "n", "no":
		fmt.Fprintf(w, testNote, what, shown)
		return nil
	case "live", "y", "yes":
		return liveShapedRefusal(name, part, shown, liveSaid)
	}
	return liveShapedRefusal(name, part, shown, "The answer wasn't live or test. "+noAnswerSaid)
}

// askLiveOrTest asks on w (stderr) and reads one line from stdin a byte at a time (no buffer that
// would swallow a later question's answer), when a person can answer.
func askLiveOrTest(w io.Writer, question string) (string, bool) {
	if !interactive() {
		return "", false
	}
	fmt.Fprint(w, question)
	return readLine(os.Stdin), true
}

// readLine reads up to a newline (or EOF, or 4 KiB) one byte at a time.
func readLine(r io.Reader) string {
	var b []byte
	one := make([]byte, 1)
	for len(b) < 4096 {
		n, err := r.Read(one)
		if n == 1 {
			if one[0] == '\n' {
				break
			}
			b = append(b, one[0])
		}
		if err != nil {
			break
		}
	}
	return string(b)
}
