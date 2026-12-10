// Package onepassword is the 1Password secret source (op://vault/item/[section/]field): values
// read with the op CLI, a batch in one op inject, and written back through op item get and op
// item edit. A suite links it with the integrations/onepassword package, whose init calls
// Register.
package onepassword

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/secrets"
)

// Register registers the op:// scheme with the secret sources, once: a second call, concurrent or
// not, does nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if !secrets.Registered("op") {
		secrets.RegisterScheme("op", secrets.SchemeDef{Check: checkOP, Source: func() secrets.Source { return &OnePassword{} }})
	}
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

// opSeg is one segment of a 1Password reference.
const opSeg = `[^/{}\x00-\x1f\x7f-][^/{}\x00-\x1f\x7f]*`

// opRE's segments never start with "-" (op would read one as a flag) and hold no control
// character.
var opRE = regexp.MustCompile(`^op://` + opSeg + `/` + opSeg + `(/` + opSeg + `)?/` + opSeg + `$`)

func checkOP(ref string) error {
	if !opRE.MatchString(ref) {
		return fmt.Errorf("%q: a 1Password reference is op://vault/item/field or op://vault/item/section/field", ref)
	}
	return nil
}

// OnePassword resolves op:// references with the 1Password CLI, all of a batch in one `op inject`
// (one sign-in prompt, not one per value). op uses whatever sign-in it has: the desktop app's
// integration, or OP_SERVICE_ACCOUNT_TOKEN.
type OnePassword struct {
	Bin string // "" for "op" on PATH
}

// Scheme is "op".
func (*OnePassword) Scheme() string { return "op" }

// ResolveBatch reads every reference with one op inject. A failed op call, or a value missing
// from its output, fails the batch.
func (o *OnePassword) ResolveBatch(ctx context.Context, refs []string) (map[string]string, error) {
	if len(refs) == 0 {
		return map[string]string{}, nil
	}
	var nb [8]byte
	if _, err := rand.Read(nb[:]); err != nil {
		return nil, err
	}
	nonce := hex.EncodeToString(nb[:])
	begin := func(i int) string { return fmt.Sprintf("<<sax-%s-%d>>", nonce, i) }
	end := func(i int) string { return fmt.Sprintf("<</sax-%s-%d>>", nonce, i) }
	var tmpl strings.Builder
	for i, r := range refs {
		fmt.Fprintf(&tmpl, "%s{{ %s }}%s\n", begin(i), r, end(i))
	}
	bin := o.Bin
	if bin == "" {
		bin = "op"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "inject")
	cmd.Stdin = strings.NewReader(tmpl.String())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := secrets.Scrub(strings.TrimSpace(stderr.String()), nil) // nothing is known yet but a key's shape
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, fmt.Errorf("1Password (op inject) failed, exit %d: %s", ee.ExitCode(), msg)
		}
		return nil, fmt.Errorf("1Password: running %s: %v (is the 1Password CLI installed?)", bin, err)
	}
	out := map[string]string{}
	text := stdout.String()
	for i, r := range refs {
		b, e := begin(i), end(i)
		bi := strings.Index(text, b)
		ei := strings.Index(text, e)
		if bi < 0 || ei < bi {
			return nil, fmt.Errorf("1Password: op inject's output has no value for %s", r)
		}
		out[r] = text[bi+len(b) : ei]
	}
	return out, nil
}

// itemMetadata are the keys of a 1Password item's JSON whose values describe it rather than hold
// what it keeps: not scrubbed from op's errors, which name them.
var itemMetadata = map[string]bool{"id": true, "title": true, "label": true, "type": true, "purpose": true,
	"category": true, "vault": true, "reference": true, "created_at": true, "updated_at": true,
	"last_edited_by": true, "version": true, "name": true}

// itemValues is every value an item holds, at any depth (fields, notesPlain, URLs, sections,
// whatever op adds), but its metadata: strings, each line of a multi-line one too, and numbers as
// written. op's errors are scrubbed of all of them.
func itemValues(doc any) []string {
	var out []string
	var walk func(v any, key string)
	walk = func(v any, key string) {
		switch x := v.(type) {
		case string:
			if itemMetadata[key] {
				return
			}
			out = append(out, x)
			if strings.Contains(x, "\n") {
				for _, l := range strings.Split(x, "\n") {
					if l = strings.TrimSpace(l); l != "" {
						out = append(out, l)
					}
				}
			}
		case float64:
			if !itemMetadata[key] {
				out = append(out, strconv.FormatFloat(x, 'f', -1, 64))
			}
		case map[string]any:
			for k, e := range x {
				walk(e, k)
			}
		case []any:
			for _, e := range x {
				walk(e, key)
			}
		}
	}
	walk(doc, "")
	return out
}

// Write stores value in the item's field: op item get reads the item as JSON, the field (by
// label, and section when the reference names one) is set, and op item edit takes the item back
// on its standard input, so the value is never on a command line or on disk.
func (o *OnePassword) Write(ctx context.Context, ref, value string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	it, err := o.field(ctx, ref, value)
	if err != nil {
		return err
	}
	it.match["value"] = value
	nb, err := json.Marshal(it.doc)
	if err != nil {
		return err
	}
	id, _ := it.doc["id"].(string)
	if id == "" {
		id = it.item
	}
	// The item goes on standard input alone: op takes piped input or --template, never both
	// ("To avoid collisions, you can't combine piped input and the '--template' flag").
	_, err = it.run(nb, "item", "edit", "--vault="+it.vault, "--", id)
	return err
}

// Preflight reads the item and finds the field a write would set, without changing it: a
// reference whose item, field or sign-in is wrong fails here, before mcp-auth opens a browser.
func (o *OnePassword) Preflight(ctx context.Context, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err := o.field(ctx, ref, "")
	return err
}

// opItem is an item read for a write, and the one field the reference names in it.
type opItem struct {
	vault, item string
	doc, match  map[string]any
	run         func(stdin []byte, args ...string) ([]byte, error)
}

// field reads ref's item with op item get and finds the field it names. value is the value about
// to be written ("" for none), scrubbed from op's errors with every field's value.
func (o *OnePassword) field(ctx context.Context, ref, value string) (*opItem, error) {
	if !opRE.MatchString(ref) {
		return nil, secrets.Check(ref)
	}
	parts := strings.Split(strings.TrimPrefix(ref, "op://"), "/")
	vault, item, field := parts[0], parts[1], parts[len(parts)-1]
	section := ""
	if len(parts) == 4 {
		section = parts[2]
	}
	bin := o.Bin
	if bin == "" {
		bin = "op"
	}
	// What op's standard error may echo (the item it was handed): the new value and every field's
	// value, scrubbed from an error before it's cut short.
	secret := []string{value}
	run := func(stdin []byte, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin) // a pipe: op reads the item from it
		} // else /dev/null, not a pipe: op item get would read item specifiers from one

		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			msg := secrets.Scrub(strings.TrimSpace(stderr.String()), secret)
			if len(msg) > 300 {
				msg = strings.ToValidUTF8(msg[:300], "") + "…"
			}
			return nil, fmt.Errorf("1Password (op %s) failed for %s: %v: %s", args[0]+" "+args[1], ref, err, msg)
		}
		return stdout.Bytes(), nil
	}
	// Flags first, then "--": the item's name is never read as a flag.
	b, err := run(nil, "item", "get", "--vault="+vault, "--format=json", "--", item)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("1Password: op item get's output for %s isn't JSON", ref)
	}
	secret = append(secret, itemValues(doc)...)
	fields, _ := doc["fields"].([]any)
	// The item is kept as it came (unknown keys and all), since op item edit takes the whole item
	// back; only the one field the reference names changes, and a reference naming several (two
	// fields of one label, no section given) is refused rather than guessed.
	var match map[string]any
	for _, f := range fields {
		fm, ok := f.(map[string]any)
		if !ok || (fm["label"] != field && fm["id"] != field) {
			continue
		}
		if section != "" {
			sec, _ := fm["section"].(map[string]any)
			if sec == nil || (sec["label"] != section && sec["id"] != section) {
				continue
			}
		}
		if match != nil {
			return nil, fmt.Errorf("1Password: %s names more than one field: name its section too (op://vault/item/section/field)", ref)
		}
		match = fm
	}
	if match == nil {
		return nil, fmt.Errorf("1Password: %s has no such field", ref)
	}
	if _, ok := match["value"]; ok {
		if _, isString := match["value"].(string); !isString {
			return nil, fmt.Errorf("1Password: %s isn't a text field", ref)
		}
	}
	return &opItem{vault: vault, item: item, doc: doc, match: match, run: run}, nil
}
