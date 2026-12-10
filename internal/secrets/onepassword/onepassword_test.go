package onepassword

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/secrets"
)

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}

// op:// references: vault, item, an optional section and a field.
func TestCheckOP(t *testing.T) {
	for _, r := range []string{"op://Vault/Item/field", "op://Private/Acme sandbox/section/password"} {
		if err := secrets.Check(r); err != nil {
			t.Errorf("%s: %v", r, err)
		}
	}
	for _, r := range []string{"op://Vault/field", "op://Vault//field"} {
		if err := secrets.Check(r); err == nil {
			t.Errorf("%s: want an error", r)
		}
	}
}

// A 1Password reference can be written; a resolver without 1Password says it can't.
func TestWritable(t *testing.T) {
	if err := secrets.NewResolver(&OnePassword{}).Writable("op://V/I/f"); err != nil {
		t.Error(err)
	}
	if err := secrets.NewResolver(secrets.Env{}).Writable("op://V/I/f"); err == nil {
		t.Error("a resolver without 1Password says op:// can be written")
	}
}

// fakeOp writes an op that answers inject from a fixed table and counts its calls.
func fakeOp(t *testing.T, values map[string]string) (bin, calls string) {
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	var sed []string
	for ref, v := range values {
		sed = append(sed, "-e 's#{{ "+ref+" }}#"+v+"#g'")
	}
	script := "#!/bin/sh\necho x >> " + calls + "\n[ \"$1\" = inject ] || exit 3\n" +
		"exec sed " + strings.Join(sed, " ") + "\n"
	bin = filepath.Join(dir, "op")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func countLines(path string) int {
	b, _ := os.ReadFile(path)
	return strings.Count(string(b), "\n")
}

func TestOnePasswordBatchesAndCaches(t *testing.T) {
	bin, calls := fakeOp(t, map[string]string{"op://V/Acme/key": "acme-secret-value-1", "op://V/Acme/s/secret": "second value 2"})
	t.Setenv("SAX_TEST_ENV_REF", "env-value-123")
	r := secrets.NewResolver(secrets.Env{}, &OnePassword{Bin: bin})
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		got, err := r.Resolve(ctx, []string{"op://V/Acme/key", "SAX_TEST_ENV_REF", "op://V/Acme/s/secret", "SAX_TEST_UNSET_REF"})
		if err != nil {
			t.Fatal(err)
		}
		if got["op://V/Acme/key"] != "acme-secret-value-1" || got["op://V/Acme/s/secret"] != "second value 2" || got["SAX_TEST_ENV_REF"] != "env-value-123" {
			t.Fatalf("got %v", got)
		}
		if _, ok := got["SAX_TEST_UNSET_REF"]; ok {
			t.Fatal("an unset variable has no value")
		}
	}
	if n := countLines(calls); n != 1 {
		t.Errorf("op ran %d times; one batch, then the invocation's cache", n)
	}
}

func TestOnePasswordFailureSaysWhy(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "op")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '[ERROR] 2026/12/03 not signed in' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := secrets.NewResolver(&OnePassword{Bin: bin}).Resolve(context.Background(), []string{"op://V/I/f"})
	if err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("got %v", err)
	}
	_, err = secrets.NewResolver(&OnePassword{Bin: filepath.Join(dir, "absent")}).Resolve(context.Background(), []string{"op://V/I/f"})
	if err == nil || !strings.Contains(err.Error(), "1Password CLI installed") {
		t.Fatalf("got %v", err)
	}
}

// 1Password's write reads the item, sets the field, and hands the item back to op item edit on its
// standard input: the value is never in op's arguments.
func TestOnePasswordWrite(t *testing.T) {
	dir := t.TempDir()
	args, stdin := filepath.Join(dir, "args"), filepath.Join(dir, "stdin")
	item := `{"id":"abc123","title":"Trackwell MCP","fields":[{"id":"f1","label":"token","value":"old-value-0123456"},{"id":"f2","label":"backup","section":{"id":"s1","label":"other"},"value":"untouched-0123"}]}`
	// Each call's arguments, one per line, then whether its standard input was a pipe.
	script := "#!/bin/sh\necho \"$@\" >> " + args + "\n" +
		"if [ -p /dev/stdin ]; then echo stdin=pipe >> " + args + "; else echo stdin=none >> " + args + "; fi\n" +
		"if [ \"$2\" = get ]; then echo '" + item + "'; exit 0; fi\n" +
		"if [ \"$2\" = edit ]; then cat /dev/stdin > " + stdin + "; exit 0; fi\nexit 3\n"
	bin := filepath.Join(dir, "op")
	os.WriteFile(bin, []byte(script), 0o755)
	r := secrets.NewResolver(&OnePassword{Bin: bin})
	if err := r.Write(context.Background(), "op://Private/Trackwell MCP/token", "new-value-0123456"); err != nil {
		t.Fatal(err)
	}
	// Exactly these two calls: op refuses piped input combined with --template, so the
	// item goes on the edit's standard input alone; the get has no pipe, from which op item get
	// would read item specifiers.
	a, _ := os.ReadFile(args)
	want := "item get --vault=Private --format=json -- Trackwell MCP\nstdin=none\n" +
		"item edit --vault=Private -- abc123\nstdin=pipe\n"
	if string(a) != want {
		t.Fatalf("op's arguments:\n%s\nwant:\n%s", a, want)
	}
	in, _ := os.ReadFile(stdin)
	var got struct {
		Fields []struct{ Label, Value string } `json:"fields"`
	}
	if err := json.Unmarshal(in, &got); err != nil || got.Fields[0].Value != "new-value-0123456" || got.Fields[1].Value != "untouched-0123" {
		t.Fatalf("the item op edit got: %s", in)
	}
	if err := r.Write(context.Background(), "op://Private/Trackwell MCP/nofield", "new-value-0123456"); err == nil {
		t.Error("a missing field was written")
	}
	// The field's label without its section names two fields: refused.
	twice := `{"id":"abc123","fields":[{"id":"f1","label":"token","value":"a-value-0123456"},{"id":"f2","label":"token","value":"b-value-0123456"}]}`
	os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$2\" = get ]; then echo '"+twice+"'; exit 0; fi\nexit 3\n"), 0o755)
	if err := r.Write(context.Background(), "op://Private/Trackwell MCP/token", "new-value-0123456"); err == nil || !strings.Contains(err.Error(), "more than one field") {
		t.Errorf("an ambiguous field: %v", err)
	}
}

// A 1Password reference can't smuggle a flag (a segment starting with -) or a control character
// into op's arguments.
func TestOnePasswordReferencesCantCarryFlags(t *testing.T) {
	for _, ref := range []string{"op://Private/--config=/tmp/evil/token", "op://-v/item/field", "op://V/item/-f", "op://V/it\rem/field", "op://V/item/sec/\x01f"} {
		if err := secrets.Check(ref); err == nil {
			t.Errorf("%q accepted", ref)
		}
	}
	if err := secrets.Check("op://Private/Trackwell MCP/token"); err != nil {
		t.Error(err)
	}
}

// op inject's standard error is scrubbed of key-shaped text before it's quoted.
func TestOnePasswordInjectErrorScrubbed(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "op")
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'bad item near ghp_0123456789abcdefghijABCDEFGHIJ' >&2\nexit 1\n"), 0o755)
	_, err := secrets.NewResolver(&OnePassword{Bin: bin}).Resolve(context.Background(), []string{"op://V/I/f"})
	if err == nil || strings.Contains(err.Error(), "ghp_0123456789abcdefghijABCDEFGHIJ") {
		t.Fatalf("got %v", err)
	}
}

// op's error never quotes the value it was given, nor the item's other values.
func TestWriteErrorNeverQuotesTheValue(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "op")
	item := `{"id":"abc123","fields":[{"id":"f1","label":"token","value":"old-value-0123456"}]}`
	os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$2\" = get ]; then echo '"+item+"'; exit 0; fi\ncat >&2; exit 1\n"), 0o755)
	err := secrets.NewResolver(&OnePassword{Bin: bin}).Write(context.Background(), "op://Private/Trackwell MCP/token", "secret-value-0123456789")
	if err == nil || strings.Contains(err.Error(), "secret-value-0123456789") || strings.Contains(err.Error(), "old-value-0123456") {
		t.Errorf("op's error: %v", err)
	}
}

// Preflight checks a write would be taken, without writing: the item has the field.
func TestPreflight(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	item := `{"id":"abc123","fields":[{"id":"f1","label":"token","value":"old-value-0123456"}]}`
	bin := filepath.Join(dir, "op")
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+args+"\nif [ \"$2\" = get ]; then echo '"+item+"'; exit 0; fi\nexit 3\n"), 0o755)
	op := secrets.NewResolver(&OnePassword{Bin: bin})
	if err := op.Preflight(ctx, "op://Private/Trackwell MCP/token"); err != nil {
		t.Errorf("an existing field: %v", err)
	}
	if err := op.Preflight(ctx, "op://Private/Trackwell MCP/nofield"); err == nil || !strings.Contains(err.Error(), "no such field") {
		t.Errorf("a missing field: %v", err)
	}
	if a, _ := os.ReadFile(args); strings.Contains(string(a), "edit") {
		t.Errorf("Preflight edited the item: %s", a)
	}
}

// Register is idempotent when called concurrently: one registers, the rest see it registered.
func TestRegisterConcurrently(t *testing.T) {
	secrets.UnregisterScheme("op")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(Register)
	}
	wg.Wait()
	if !secrets.Registered("op") {
		t.Fatal("op:// isn't registered")
	}
}
