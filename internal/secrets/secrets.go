// Package secrets resolves secret references, host-side, into real values: a credential's
// Secrets, the harness's key and the judge's. A reference is a bare variable name (the
// environment, as before), or a URI naming a secret manager:
//
//	ANTHROPIC_API_KEY                 an environment variable
//	op://Vault/Item/field             1Password, through the op CLI (op://Vault/Item/section/field
//	                                  too), with the onepassword integration
//	gcpsm://project/name[/version]    Google Secret Manager (version: a number or latest, the
//	                                  default), with the gcp integration
//	file:///absolute/path             a file of this user's, 0600, outside every git working tree
//	awssm://…, azkv://…, vault://…    AWS Secrets Manager, Azure Key Vault, HashiCorp Vault: known,
//	                                  refused by this build
//
// Values are cached in memory for one invocation (the process) only: never on disk, never across
// runs, never printed. References aren't secret: the manifest shows them. Sources that can be
// written (Writer: 1Password, Secret Manager, files) take a new value back (Resolver.Write).
package secrets

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/redact"
)

// Source resolves the references of one scheme, in one batch (one op call, parallel API calls).
// A Resolver calls it only with references Check accepted, and caches what it returns (the
// environment's excepted) for the invocation only. A source never writes a value to disk or
// prints one, and its errors never carry one.
//
// The environment and files are this package's; other schemes register (RegisterScheme) from
// their integration's package, which a suite links by importing it.
type Source interface {
	Scheme() string // "" for the environment
	// ResolveBatch resolves refs, all of this source's scheme. A reference with no value (an
	// unset variable) is absent from the map; an error is for a source that couldn't be asked.
	ResolveBatch(ctx context.Context, refs []string) (map[string]string, error)
}

// SchemeDef is one reference scheme: how a reference's syntax is checked, the source Default
// resolves it with, what makes one offline unwritable, and the one spelling every spelling of a
// reference is cached and locked under.
type SchemeDef struct {
	Check    func(ref string) error // the reference's syntax
	Source   func() Source          // Default's source
	Writable func(ref string) error // nil, or why ref can't be written, offline
	// Canonical is ref's one spelling (gcpsm://p/n/latest is gcpsm://p/n): nil when every
	// spelling is its own.
	Canonical func(ref string) string
}

var (
	schemeMu sync.RWMutex
	// schemes are every scheme this build resolves, by name ("" for a variable name): the
	// environment and files, and what integrations registered.
	schemes = map[string]SchemeDef{
		"":     {Check: checkEnv, Source: func() Source { return Env{} }},
		"file": {Check: checkFileRef, Source: func() Source { return File{} }, Writable: fileWritable},
	}
)

// refusedSchemes are the schemes this build knows and refuses, with their secret manager's name.
var refusedSchemes = map[string]string{
	"awssm": "AWS Secrets Manager",
	"azkv":  "Azure Key Vault",
	"vault": "HashiCorp Vault",
}

// OPRefRE is a 1Password reference's syntax: op://vault/item/field or op://vault/item/section/field,
// no segment starting with "-" (op would read one as a flag) or holding a control character.
var OPRefRE = regexp.MustCompile(`^op://` + opSeg + `/` + opSeg + `(/` + opSeg + `)?/` + opSeg + `$`)

const opSeg = `[^/{}\x00-\x1f\x7f-][^/{}\x00-\x1f\x7f]*`

// GCPSMRefRE is a Google Secret Manager reference's syntax: gcpsm://project/name[/version], the
// version a number or latest.
var GCPSMRefRE = regexp.MustCompile(`^gcpsm://([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]+)/([A-Za-z0-9_-]{1,255})(/([0-9]+|latest))?$`)

// unlinkedSyntax are the unlinked schemes' syntax, checked before a reference of one is refused
// for its missing package, so a reference reads the same in every build.
var unlinkedSyntax = map[string]struct {
	re   *regexp.Regexp
	form string
}{
	"op":    {OPRefRE, "a 1Password reference is op://vault/item/field or op://vault/item/section/field"},
	"gcpsm": {GCPSMRefRE, "a Secret Manager reference is gcpsm://project/name or gcpsm://project/name/version (a number or latest)"},
}

// unlinkedSchemes are the schemes an integration package provides, by its name
// (integrations/<name>): a reference of one it didn't register is refused with the import line.
var unlinkedSchemes = map[string]string{
	"op":    "onepassword",
	"gcpsm": "gcp",
}

// RegisterScheme adds a scheme; a name registered twice panics (UnregisterScheme it first). The
// process's resolver (Default) takes its source at once, keeping what it has cached.
func RegisterScheme(name string, d SchemeDef) {
	if name == "" || d.Check == nil || d.Source == nil {
		panic("secrets: a scheme needs a name, a Check and a Source")
	}
	schemeMu.Lock()
	if _, dup := schemes[name]; dup {
		schemeMu.Unlock()
		panic("secrets: scheme " + name + " registered twice")
	}
	schemes[name] = d
	schemeMu.Unlock()
	if r := defaultResolver(false); r != nil {
		r.setSource(name, d.Source())
	}
}

// UnregisterScheme removes a registered scheme, and its source from the process's resolver (for
// tests).
func UnregisterScheme(name string) {
	schemeMu.Lock()
	delete(schemes, name)
	schemeMu.Unlock()
	if r := defaultResolver(false); r != nil {
		r.setSource(name, nil)
	}
}

// Registered reports whether a scheme is registered (an integration's Register is idempotent
// with it).
func Registered(name string) bool {
	_, ok := schemeDef(name)
	return ok
}

func schemeDef(name string) (SchemeDef, bool) {
	schemeMu.RLock()
	defer schemeMu.RUnlock()
	d, ok := schemes[name]
	return d, ok
}

// supported are the URI schemes this build resolves, sorted.
func supported() []string {
	schemeMu.RLock()
	defer schemeMu.RUnlock()
	var out []string
	for name := range schemes {
		if name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// refusedURIs matches a reference of a refused scheme with something after ://: built from
// refusedSchemes, so a scheme refused there is refused here.
var refusedURIs = func() *regexp.Regexp {
	var names []string
	for name := range refusedSchemes {
		names = append(names, regexp.QuoteMeta(name))
	}
	sort.Strings(names)
	return regexp.MustCompile(`^(` + strings.Join(names, "|") + `)://\S+$`)
}()

// Scheme is a reference's scheme: "" for a variable name, else the URI's ("op", "gcpsm"…).
func Scheme(ref string) string {
	if i := strings.Index(ref, "://"); i > 0 {
		return ref[:i]
	}
	return ""
}

// Check checks a reference's syntax offline, without resolving it: a variable name,
// file:///absolute/path, or a registered scheme's (op://vault/item/[section/]field with the
// onepassword integration, gcpsm://project/name[/version] with the gcp integration). A scheme an
// unlinked integration provides is an *optin.Error naming its import. awssm://, azkv:// and
// vault:// are known but refused: a *RefusedError, which wraps ErrRefused. Any other scheme is an
// error.
func Check(ref string) error {
	s := Scheme(ref)
	sc, ok := schemeDef(s)
	if !ok {
		if name, refused := refusedSchemes[s]; refused {
			if !refusedURIs.MatchString(ref) {
				return fmt.Errorf("%q: an empty %s reference", ref, name)
			}
			return &RefusedError{Ref: ref, Name: name}
		}
		if pkg, known := unlinkedSchemes[s]; known {
			if syn := unlinkedSyntax[s]; syn.re != nil && !syn.re.MatchString(ref) {
				return fmt.Errorf("%q: %s", ref, syn.form)
			}
			return &optin.Error{What: s + "://", Package: pkg}
		}
		// Never the value itself: it may be a secret given where its reference belongs (a
		// connection string with its password, say).
		return fmt.Errorf("unknown secret scheme %s:// (this build resolves variable names, %s)", s, strings.Join(withSuffix(supported(), "://"), ", "))
	}
	if err := sc.Check(ref); err == errNotEnv {
		// Never quoted: a value that's neither is most often the secret itself, given by mistake.
		return fmt.Errorf("the value (%d characters, not shown) is neither a variable name nor a secret reference (%s)", len(ref), strings.Join(withSuffix(supported(), "://"), ", "))
	} else if err != nil {
		return err
	}
	return nil
}

// Canonical is ref's one spelling, under which its value is cached and a token's lock is named:
// gcpsm://p/n/latest is gcpsm://p/n, so a write through one spelling is what the other reads. A
// reference of a scheme with no Canonical, or of none registered, is its own.
func Canonical(ref string) string {
	if sc, ok := schemeDef(Scheme(ref)); ok && sc.Canonical != nil {
		return sc.Canonical(ref)
	}
	return ref
}

// errNotEnv is checkEnv's refusal, which Check words.
var errNotEnv = errors.New("not a variable name")

func checkEnv(ref string) error {
	if !envNameRE.MatchString(ref) {
		return errNotEnv // Check names the schemes (supported() would make schemes refer to itself)
	}
	return nil
}

func checkFileRef(ref string) error {
	if m := fileRE.FindStringSubmatch(ref); m == nil || filepath.Clean(m[1]) != m[1] {
		return fmt.Errorf("%q: a file reference is file:// and an absolute, clean path", ref)
	}
	return nil
}

func withSuffix(xs []string, s string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = x + s
	}
	return out
}

// ErrRefused is wrapped by a RefusedError.
var ErrRefused = errors.New("a secret source this build doesn't support")

// Known reports whether ref is a reference by its syntax, never a value: Check passes, or it names
// a scheme an opt-in package reads (a build without it says so when it resolves) or one sax names
// and refuses (which says so in its own words).
func Known(ref string) bool {
	err := Check(ref)
	var optIn *optin.Error
	var refused *RefusedError
	return err == nil || errors.As(err, &optIn) || errors.As(err, &refused)
}

// IsRef reports whether ref is a secret reference by its form, the one rule every config reader
// uses: an upper-case variable's name (A-Z, digits and underscores, not starting with a digit)
// that nothing reads as a key (redact.KeyShapedRE, the built-in formats), or a URI Known accepts.
// How a message shows a reference is Shown's, apart: a valid name may still be shown by its length.
func IsRef(ref string) bool {
	if Scheme(ref) != "" {
		return Known(ref)
	}
	return upperVarRE.MatchString(ref) && !redact.KeyShapedRE.MatchString(ref) &&
		len(detect.Builtin().Detect(ref, detect.Position{Where: detect.Text})) == 0
}

// upperVarRE is a variable's name as a config writes one: upper case, digits, underscores.
var upperVarRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// RefRule is IsRef's rule in words, for messages.
const RefRule = "a variable's name in UPPER_CASE (letters, digits and underscores) or a secret reference (op://..., gcpsm://..., file:///...)"

// RefusedError is a reference to a secret manager sax knows but doesn't resolve yet.
type RefusedError struct{ Ref, Name string }

// Error names the secret manager and its scheme.
func (e *RefusedError) Error() string {
	return fmt.Sprintf("%s references (%s) aren't supported by this build yet", e.Name, Scheme(e.Ref)+"://")
}

// Unwrap is ErrRefused.
func (e *RefusedError) Unwrap() error { return ErrRefused }

// Describe is how messages name a reference: the variable for a name, else the URI.
// A value that doesn't read as a reference (Shown) is told by its length alone.
func Describe(ref string) string {
	if !looksLikeRef(ref) {
		return Shown(ref)
	}
	if Scheme(ref) == "" {
		return "the variable " + ref
	}
	return ref
}

// Shown is how a message names a reference that may be a pasted secret (a key given where its
// variable belongs): the reference itself only when it reads as one, else its length alone, "(a
// value of N characters, not shown)". A reference reads as one when Check accepts it, nothing in it
// is shaped like a key (redact.KeyShapedRE), and a variable's name is upper case
// (OPENAI_API_KEY) whose parts between underscores are words: none over 16 characters, none of 12
// or more mixing letters and digits. A long run of letters and digits is a key, not a name.
func Shown(ref string) string {
	if !looksLikeRef(ref) {
		return fmt.Sprintf("(a value of %d characters, not shown)", len(ref))
	}
	return ref
}

// conventionalVar is a variable's name as people write one: upper case, digits, underscores.
var conventionalVar = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*$`)

func looksLikeRef(ref string) bool {
	if ref == "" || Check(ref) != nil || redact.KeyShapedRE.MatchString(ref) {
		return false
	}
	if Scheme(ref) != "" {
		return true
	}
	if !conventionalVar.MatchString(ref) {
		return false
	}
	for _, part := range strings.Split(ref, "_") {
		digits := strings.IndexFunc(part, func(c rune) bool { return c >= '0' && c <= '9' }) >= 0
		letters := strings.IndexFunc(part, func(c rune) bool { return c >= 'A' && c <= 'Z' }) >= 0
		if len(part) > 16 || (len(part) >= 12 && digits && letters) {
			return false
		}
	}
	return true
}

// Resolver resolves references through its sources and caches the values for its lifetime.
type Resolver struct {
	sources map[string]Source

	// skipOthers leaves references of schemes it has no source for unresolved (EnvOnly).
	skipOthers bool

	mu    sync.Mutex
	cache map[string]string // values of every source but the environment, by cacheKey
	// inflight are the cache keys a Resolve is fetching now, each closed when it's done: another
	// Resolve of one waits for it rather than ask the source again (a second op sign-in prompt).
	inflight map[string]chan struct{}
}

// cacheKey is the one spelling a reference's value is cached under (Canonical).
func cacheKey(ref string) string { return Canonical(ref) }

// EnvOnly reads variable names from the environment and leaves every other reference
// unresolved, without asking any secret manager: for what must never prompt or reach the
// network (the manifest's second redaction layer).
func EnvOnly() *Resolver {
	r := NewResolver(Env{})
	r.skipOthers = true
	return r
}

// NewResolver resolves through the given sources, by scheme.
func NewResolver(sources ...Source) *Resolver {
	r := &Resolver{sources: map[string]Source{}, cache: map[string]string{}, inflight: map[string]chan struct{}{}}
	for _, s := range sources {
		r.sources[s.Scheme()] = s
	}
	return r
}

var (
	defaultMu  sync.Mutex
	defaultRes *Resolver
)

// Default is the process's resolver, with every source this build has: the environment, files
// (file://) and what integrations registered (op://, gcpsm://), the ones registered later too.
// Its cache lasts as long as the invocation (the process): values are never written to disk or
// kept across runs.
func Default() *Resolver { return defaultResolver(true) }

// defaultResolver is the process's resolver, made (with every registered scheme's source) when
// make is set and there is none yet; nil otherwise.
func defaultResolver(make bool) *Resolver {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultRes == nil && make {
		schemeMu.RLock()
		var srcs []Source
		for _, sc := range schemes {
			srcs = append(srcs, sc.Source())
		}
		schemeMu.RUnlock()
		defaultRes = NewResolver(srcs...)
	}
	return defaultRes
}

// setSource sets (or, nil, removes) the source of a scheme.
func (r *Resolver) setSource(scheme string, s Source) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s == nil {
		delete(r.sources, scheme)
		return
	}
	r.sources[scheme] = s
}

// source is the resolver's source of a scheme.
func (r *Resolver) source(scheme string) (Source, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sources[scheme]
	return s, ok
}

// Resolve resolves refs, one batch per scheme. A reference with no value is absent from the
// result. The environment is read every time (it's the environment); other sources' values are
// cached, under one spelling per value (cacheKey), and a value another Resolve is fetching is
// waited for, not fetched twice.
func (r *Resolver) Resolve(ctx context.Context, refs []string) (map[string]string, error) {
	out := map[string]string{}
	var env []string
	spellings := map[string][]string{} // cache key → the references given for it
	var pending []string               // cache keys, in the order given
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		if err := Check(ref); err != nil {
			if r.skipOthers {
				// EnvOnly: a reference it can't read (another scheme, or one malformed) is left
				// unresolved, so it never empties what the others resolve.
				continue
			}
			return nil, err
		}
		if Scheme(ref) == "" {
			env = append(env, ref)
			continue
		}
		k := cacheKey(ref)
		if spellings[k] == nil {
			pending = append(pending, k)
		}
		spellings[k] = append(spellings[k], ref)
	}
	if len(env) > 0 {
		if err := r.fetch(ctx, map[string][]string{"": env}, out, func(k string) []string { return []string{k} }); err != nil {
			return nil, err
		}
	}
	for len(pending) > 0 {
		// Each key is cached, being fetched by another Resolve (waited for, then looked at
		// again), or claimed and fetched here.
		claimed := map[string][]string{}
		var waitKeys []string
		var waits []chan struct{}
		r.mu.Lock()
		for _, k := range pending {
			if v, ok := r.cache[k]; ok {
				for _, ref := range spellings[k] {
					out[ref] = v
				}
				continue
			}
			if ch, ok := r.inflight[k]; ok {
				waitKeys, waits = append(waitKeys, k), append(waits, ch)
				continue
			}
			r.inflight[k] = make(chan struct{})
			claimed[Scheme(k)] = append(claimed[Scheme(k)], k)
		}
		r.mu.Unlock()
		err := r.fetchClaimed(ctx, claimed, out, func(k string) []string { return spellings[k] })
		if err != nil {
			return nil, err
		}
		// No claim is held while waiting: two Resolves never wait on each other.
		for _, ch := range waits {
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		// Looked at again: cached now, or (the other fetch failed, or found no value) fetched here.
		pending = nil
		for _, k := range waitKeys {
			r.mu.Lock()
			v, ok := r.cache[k]
			r.mu.Unlock()
			if ok {
				for _, ref := range spellings[k] {
					out[ref] = v
				}
			} else {
				pending = append(pending, k)
			}
		}
	}
	return out, nil
}

// fetchClaimed is fetch for keys this Resolve claimed, released however it ends (a source's
// panic too), so no other Resolve waits on them for ever.
func (r *Resolver) fetchClaimed(ctx context.Context, claimed map[string][]string, out map[string]string, refsOf func(string) []string) error {
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, ks := range claimed {
			for _, k := range ks {
				close(r.inflight[k])
				delete(r.inflight, k)
			}
		}
	}()
	return r.fetch(ctx, claimed, out, refsOf)
}

// fetch asks each scheme's source for its keys, in scheme order, and sets every reference given
// for a key (refsOf) in out, trimmed of edge whitespace; values of every source but the
// environment are cached.
func (r *Resolver) fetch(ctx context.Context, byScheme map[string][]string, out map[string]string, refsOf func(string) []string) error {
	schemes := make([]string, 0, len(byScheme))
	for s := range byScheme {
		schemes = append(schemes, s)
	}
	sort.Strings(schemes)
	for _, s := range schemes {
		src, ok := r.source(s)
		if !ok {
			if r.skipOthers {
				continue
			}
			return fmt.Errorf("no source for %s:// references", s)
		}
		vals, err := src.ResolveBatch(ctx, byScheme[s])
		if err != nil {
			return err
		}
		for k, v := range vals {
			// Edge whitespace is never part of a key: a value stored with echo ends in "\n", and
			// the proxy's shield would search for the value with it while a vendor echoes it
			// without, handing the agent the real key. Interior newlines (a PEM key's) stay.
			if v = strings.TrimSpace(v); v == "" {
				continue
			}
			for _, ref := range refsOf(k) {
				out[ref] = v
			}
			if s != "" {
				r.mu.Lock()
				r.cache[k] = v
				r.mu.Unlock()
			}
		}
	}
	return nil
}

// Forget drops refs' cached values, so the next Resolve asks their sources again.
func (r *Resolver) Forget(refs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ref := range refs {
		delete(r.cache, cacheKey(ref))
	}
}

// Get resolves one reference: "" with no error when it has no value (an unset variable).
func (r *Resolver) Get(ctx context.Context, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	m, err := r.Resolve(ctx, []string{ref})
	if err != nil {
		return "", err
	}
	return m[ref], nil
}
