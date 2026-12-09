package detect

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Format is a secret format a suite registers (vendor.json's secret_formats, Product.SecretFormats).
type Format struct {
	// Name is the marker's name: "[redacted format/<name>]"; lower case letters, digits, "_" and "-".
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	// Example, when given, is a made-up value Pattern matches whole.
	Example string `json:"example,omitempty"`
	// In scopes the format to slots ("header:X-Session", "field:session", "query:key"), matched
	// against the slot's whole value, or, with Host, to that host's URL path segments ("path"). Empty: everywhere.
	In []string `json:"in,omitempty"`
	// Host scopes the format to one host's exchanges (its headers, URLs, bodies, fields and query values) and to text
	// with no host (free text).
	Host string `json:"host,omitempty"`
}

// NotSecret spares values from the built-in formats and the slots: by slot (In, with an optional Host), or by
// Pattern, never both. It never spares a configured value, a substituted token or a registered format.
type NotSecret struct {
	In      []string `json:"in,omitempty"`
	Host    string   `json:"host,omitempty"`
	Pattern string   `json:"pattern,omitempty"`
}

// KeyPatternsRemoved is the refusal of a suite that still sets Product.KeyPatterns, which registered formats
// replace, naming the entry to write for its first pattern.
func KeyPatternsRemoved(first string) error {
	return fmt.Errorf("Product.KeyPatterns is removed: register each as a secret format, such as SecretFormats: []sax.SecretFormat{{Name: \"key-1\", Pattern: %q}} (a fixed prefix of 3 or more characters, then a bounded run of letters, digits and _-+=~, such as sk-[A-Za-z0-9_-]{20,})", first)
}

// Config is a suite's registered formats and not_secrets entries, as vendor.json and the proxy's configuration
// carry them.
type Config struct {
	Formats    []Format    `json:"secret_formats,omitempty"`
	NotSecrets []NotSecret `json:"not_secrets,omitempty"`
}

// Validate checks every format (Format.Validate, against the not_secrets patterns) and every not_secrets entry
// (NotSecret.Validate), and that no two formats share a name.
func (c Config) Validate() error {
	names := map[string]bool{}
	for i, f := range c.Formats {
		if err := f.Validate(c.NotSecrets); err != nil {
			return fmt.Errorf("secret_formats[%d]: %w", i, err)
		}
		if names[f.Name] {
			return fmt.Errorf("secret_formats[%d]: a second format named %q", i, f.Name)
		}
		names[f.Name] = true
	}
	for i, n := range c.NotSecrets {
		if err := n.Validate(); err != nil {
			return fmt.Errorf("not_secrets[%d]: %w", i, err)
		}
	}
	return nil
}

// Detector is the registered formats' detector (Compile), nil when there are none or one isn't valid (Validate
// reports it).
func (c Config) Detector() Detector {
	if len(c.Formats) == 0 {
		return nil
	}
	d, err := Compile(c.Formats)
	if err != nil {
		return nil
	}
	return d
}

// Scoped is the detector of the registered formats with a scope (in or host), nil when there are none or one isn't
// valid: the slot detector runs it on the values it reads at their positions.
func (c Config) Scoped() Detector {
	var fs []Format
	for _, f := range c.Formats {
		if len(f.In) > 0 || f.Host != "" {
			fs = append(fs, f)
		}
	}
	if len(fs) == 0 {
		return nil
	}
	d, err := Compile(fs)
	if err != nil {
		return nil
	}
	return d
}

// Slots is the slot detector for a run: the slot list, plus the credentials' placements (PlacementSlot) and the
// names the formats' In lists, minus the not_secrets slot entries, with the scoped formats.
func (c Config) Slots(placements []string) *Slots {
	s := &Slots{Scoped: c.Scoped()}
	for _, p := range placements {
		if k, ok := PlacementSlot(p); ok {
			s.Extra = append(s.Extra, k)
		}
	}
	for _, f := range c.Formats {
		for _, in := range f.In {
			if w, name, err := parseIn(in); err == nil {
				s.Extra = append(s.Extra, w.String()+":"+name)
			}
		}
	}
	for _, n := range c.NotSecrets {
		if len(n.In) > 0 {
			s.Not = append(s.Not, n)
		}
	}
	return s
}

// CheckPlacements refuses a not_secrets slot entry naming a credential's placement: the slot a credential goes in
// always holds a secret.
func (c Config) CheckPlacements(placements []string) error {
	slots := map[string]bool{}
	for _, p := range placements {
		if k, ok := PlacementSlot(p); ok {
			slots[k] = true
		}
	}
	for i, n := range c.NotSecrets {
		for _, in := range n.In {
			if w, name, err := parseIn(in); err == nil && slots[w.String()+":"+name] {
				return fmt.Errorf("not_secrets[%d]: %q is where a credential goes, and always holds a secret", i, in)
			}
		}
	}
	return nil
}

// NotSecretPatterns are the not_secrets patterns, anchored (CompileNotSecrets), for Set.NotSecrets.
func (c Config) NotSecretPatterns() []*regexp.Regexp { return CompileNotSecrets(c.NotSecrets) }

// Matches reports whether v holds a match of a built-in or registered format that the not_secrets patterns don't
// spare, at no position: what a file scanner asks.
func (c Config) Matches(v string) bool {
	s := &Set{Builtin: []Detector{Builtin()}, NotSecrets: c.NotSecretPatterns()}
	if d := c.Detector(); d != nil {
		s.Registered = []Detector{d}
	}
	spans, _ := s.Spans(v, Position{})
	return len(spans) > 0
}

var (
	formatNameRE = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	// keyLikeNameRE is a name starting the way keys do, which the key-shape scrubbers would
	// rewrite inside a marker.
	keyLikeNameRE = regexp.MustCompile(`^(?:[spr]k[-_]|xox|gh[pousr]_)`)
)

// scopeOf is the validator's scope for a format.
func (f Format) scopeOf() scope {
	switch {
	case len(f.In) == 1 && f.In[0] == "path":
		return scopePath
	case len(f.In) > 0:
		return scopeSlot
	case f.Host != "":
		return scopeHost
	}
	return scopeUnscoped
}

// Validate checks a format: its name, its scope, its pattern (validatePattern) and its example, which must match
// it whole and match none of notSecrets' patterns.
func (f Format) Validate(notSecrets []NotSecret) error {
	if !formatNameRE.MatchString(f.Name) {
		return fmt.Errorf("secret format name %q: lower-case letters, digits, _ and - only, 1 to 64 characters", f.Name)
	}
	if keyLikeNameRE.MatchString(f.Name) {
		return fmt.Errorf("secret format name %q starts like a key (sk-, sk_, pk-, xox, gh…): name it by what it is, such as live-key", f.Name)
	}
	if err := validHost(f.Host); err != nil {
		return fmt.Errorf("secret format %q: %w", f.Name, err)
	}
	path := false
	for _, in := range f.In {
		if in == "path" {
			path = true
			continue
		}
		if _, _, err := parseIn(in); err != nil {
			return fmt.Errorf("secret format %q: %w", f.Name, err)
		}
	}
	if path && (len(f.In) > 1 || f.Host == "") {
		return fmt.Errorf("secret format %q: in [\"path\"] stands alone and needs a host", f.Name)
	}
	if err := validatePattern(f.Pattern, f.scopeOf()); err != nil {
		return fmt.Errorf("secret format %q: %w", f.Name, err)
	}
	if f.Example != "" {
		if !regexp.MustCompile(anchored(f.Pattern)).MatchString(f.Example) {
			return fmt.Errorf("secret format %q: its example doesn't match its pattern whole", f.Name)
		}
		for _, re := range CompileNotSecrets(notSecrets) {
			if re.MatchString(f.Example) {
				return fmt.Errorf("secret format %q: its example matches a not_secrets pattern", f.Name)
			}
		}
	}
	return nil
}

// Validate checks a not_secrets entry: a slot list (with an optional host) or a pattern, never both; never
// Authorization or Proxy-Authorization.
func (n NotSecret) Validate() error {
	switch {
	case n.Pattern != "" && (len(n.In) > 0 || n.Host != ""):
		return errors.New("not_secrets: an entry has a pattern or a slot list (in, with an optional host), not both")
	case n.Pattern == "" && len(n.In) == 0:
		return errors.New("not_secrets: an entry needs a pattern or a slot list (in)")
	}
	if n.Pattern != "" {
		if _, err := regexp.Compile(n.Pattern); err != nil {
			return fmt.Errorf("not_secrets: pattern %q doesn't compile: %v", n.Pattern, err)
		}
		return nil
	}
	if err := validHost(n.Host); err != nil {
		return fmt.Errorf("not_secrets: %w", err)
	}
	for _, in := range n.In {
		w, name, err := parseIn(in)
		if err != nil {
			return fmt.Errorf("not_secrets: %w", err)
		}
		if w == Header && (name == "authorization" || name == "proxy_authorization") {
			return fmt.Errorf("not_secrets: %q always holds a credential and can't be spared", in)
		}
	}
	return nil
}

// CompileNotSecrets compiles the pattern entries of notSecrets, anchored to match a value whole, for Set.NotSecrets.
// Entries that aren't valid patterns, and slot entries, are left out.
func CompileNotSecrets(notSecrets []NotSecret) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, n := range notSecrets {
		if n.Pattern == "" {
			continue
		}
		if re, err := regexp.Compile(anchored(n.Pattern)); err == nil {
			out = append(out, re)
		}
	}
	return out
}

// parseIn reads a slot entry of In: "header:", "field:" or "query:" and a name, normalized.
func parseIn(in string) (Where, string, error) {
	kind, name, ok := strings.Cut(in, ":")
	if !ok || strings.TrimSpace(name) == "" {
		return 0, "", fmt.Errorf("in %q: header:, field: or query: and a name", in)
	}
	var w Where
	switch kind {
	case "header":
		w = Header
	case "field":
		w = Field
	case "query":
		w = Query
	default:
		return 0, "", fmt.Errorf("in %q: header:, field: or query: and a name", in)
	}
	return w, Normalize(name), nil
}

func validHost(h string) error {
	if h == "" {
		return nil
	}
	if strings.ContainsAny(h, "/: \t\r\n@") {
		return fmt.Errorf("host %q: a host name alone (api.example.test), no scheme, port or path", h)
	}
	return nil
}

// Compile validates formats and returns their detector: each match is a Known span of kind "format/<name>". An
// unscoped format applies everywhere, where no letter, digit, "_" or "-" comes just before it; a host-scoped one
// only to that host's text (its headers, URLs, bodies, fields and query values) and to text with no host (free
// text), or with In ["path"] to that host's path segments only; a slot-scoped one only to the value of a slot it
// names, matched whole.
func Compile(formats []Format) (Detector, error) {
	var d registered
	for _, f := range formats {
		if err := f.Validate(nil); err != nil {
			return nil, err
		}
		c := compiledFormat{Format: f, host: strings.ToLower(f.Host)}
		if f.scopeOf() == scopeSlot {
			c.re = regexp.MustCompile(anchored(f.Pattern))
			c.slots = map[string]bool{}
			for _, in := range f.In {
				w, name, _ := parseIn(in)
				c.slots[w.String()+":"+name] = true
			}
		} else {
			c.re = regexp.MustCompile(f.Pattern)
			c.path = len(f.In) == 1 && f.In[0] == "path"
		}
		d = append(d, c)
	}
	return d, nil
}

type compiledFormat struct {
	Format
	re    *regexp.Regexp
	host  string
	path  bool
	slots map[string]bool
}

type registered []compiledFormat

func (d registered) Detect(text string, at Position) []Span {
	var out []Span
	host := at.Host
	if at.Where == URL && host == "" {
		host = urlHost(text) // a URL names its own host
	}
	for _, f := range d {
		kind := "format/" + f.Name
		// Text with no host (free text, a hostless JSON's members): a host-only format (it has a fixed prefix)
		// applies there wherever it matches.
		hostOnly := f.host != "" && f.slots == nil && !f.path
		if f.host != "" && !strings.EqualFold(host, f.host) && !(hostOnly && host == "") {
			continue
		}
		switch {
		case f.slots != nil:
			if f.slots[at.Where.String()+":"+Normalize(at.Name)] && f.re.MatchString(text) {
				out = append(out, Span{Start: 0, End: len(text), Kind: kind, Known: true})
			}
			continue
		case f.path && at.Where != Path:
			continue
		}
		for _, m := range bounded(f.re, text) {
			out = append(out, Span{Start: m[0], End: m[1], Kind: kind, Known: true})
		}
	}
	return out
}

// Unscoped is the registered formats' detector d (Compile) without its scoped formats (in or host), nil when none is
// left: for text already redacted at its position and host, where only an unscoped format may apply again. Any
// other detector is returned as it is.
func Unscoped(d Detector) Detector {
	r, ok := d.(registered)
	if !ok {
		return d
	}
	var out registered
	for _, f := range r {
		if len(f.In) == 0 && f.Host == "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
