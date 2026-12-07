package sax

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/store"
)

// memStore is run storage in memory under the test scheme sxmem:// (registered for one test), as
// an integration's store is: the run-storage round trip without a bucket. Its files are keyed by
// their path from the store's root (runID/name).
type memStore struct {
	mu    sync.Mutex
	files map[string][]byte
}

// memStoreFor registers sxmem:// for the test and returns the one store it opens.
func memStoreFor(t *testing.T) *memStore {
	t.Helper()
	m := &memStore{files: map[string][]byte{}}
	store.Register(store.Def{Scheme: "sxmem", Usage: "sxmem://x (a test's)", Open: func(string) (store.Store, error) { return m, nil }})
	t.Cleanup(func() { store.Unregister("sxmem") })
	return m
}

func (m *memStore) Name() string { return "sxmem://x" }

func (m *memStore) PutRun(_ context.Context, runID, localDir string, unsafe []string) error {
	if err := store.CheckRunID(runID); err != nil {
		return err
	}
	return filepath.WalkDir(localDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(localDir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && store.Skipped(rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || store.Skipped(rel) || slices.Contains(unsafe, rel) {
			return nil
		}
		b, err := store.ReadRegular(localDir, filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		m.mu.Lock()
		m.files[path.Join(runID, rel)] = b
		m.mu.Unlock()
		return nil
	})
}

func (m *memStore) List(_ context.Context, prefix string) ([]string, error) {
	if err := store.CheckRunID(prefix); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.files {
		if strings.HasPrefix(k, strings.TrimSuffix(prefix, "/")+"/") {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}

// RunFiles is the run markers under prefix, without those inside a run.
func (m *memStore) RunFiles(ctx context.Context, prefix string) ([]string, error) {
	all, err := m.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	runs := map[string]bool{}
	var markers []string
	for _, f := range all {
		if b := path.Base(f); b == "record.json" || b == "classification.json" {
			runs[path.Dir(f)] = true
			markers = append(markers, f)
		}
	}
	var out []string
	for _, f := range markers {
		inner := false
		for d := path.Dir(path.Dir(f)); d != "." && d != "/"; d = path.Dir(d) {
			inner = inner || runs[d]
		}
		if !inner {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *memStore) ReadFile(_ context.Context, runID, name string) ([]byte, error) {
	if err := store.CheckRunID(runID); err != nil || !store.SafeRel(name) {
		return nil, fmt.Errorf("run %q, file %q: outside the run", runID, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[path.Join(runID, name)]
	if !ok {
		return nil, fmt.Errorf("%s: %w", path.Join(runID, name), store.ErrNotFound)
	}
	return b, nil
}

func (m *memStore) FetchRun(ctx context.Context, runID, localDir string) error {
	files, err := m.List(ctx, runID)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no run %s: %w", runID, store.ErrNotFound)
	}
	for _, f := range files {
		rel := strings.TrimPrefix(f, strings.TrimSuffix(runID, "/")+"/")
		t := filepath.Join(localDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(t), 0o700); err != nil {
			return err
		}
		m.mu.Lock()
		b := m.files[f]
		m.mu.Unlock()
		if err := os.WriteFile(t, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (m *memStore) PutFile(_ context.Context, runID, name string, data []byte) error {
	if err := store.CheckRunID(runID); err != nil || !store.SafeRel(name) {
		return fmt.Errorf("run %q, file %q: outside the run", runID, name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path.Join(runID, name)] = data
	return nil
}

// Names is every file's path from the store's root, sorted.
func (m *memStore) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.files))
}

// Object is the file at name (its path from the store's root).
func (m *memStore) Object(name string) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.files[name]
}

// memLocker is locks in memory under the test scheme sxmem:// (registered for one test), as an
// integration's locker is.
type memLocker struct {
	mu   sync.Mutex
	held map[string]bool
}

// memLockerFor registers sxmem:// locks for the test and returns the one locker it opens.
func memLockerFor(t *testing.T) *memLocker {
	t.Helper()
	l := &memLocker{held: map[string]bool{}}
	lock.Register(lock.Def{Scheme: "sxmem", Usage: "sxmem://x (a test's)", Open: func(string) (lock.Locker, error) { return l, nil }})
	t.Cleanup(func() { lock.Unregister("sxmem") })
	return l
}

func (l *memLocker) Acquire(_ context.Context, names []string) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, n := range names {
		if l.held[n] {
			return nil, fmt.Errorf("%s is held", n)
		}
	}
	for _, n := range names {
		l.held[n] = true
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, n := range names {
				delete(l.held, n)
			}
		})
	}, nil
}

// Held is how many locks are held.
func (l *memLocker) Held() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held)
}

// A run with -store is uploaded once it's redacted: nothing uploaded holds a real value, and the
// files that hold real values (the proxy's) or don't belong (the binary, the live folders) stay
// behind. report reads it back through the store, and judge fetches it and writes its verdict
// back.
func TestRunStorageRoundTrip(t *testing.T) {
	m := memStoreFor(t)
	t.Chdir(t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_HOOK_SECRET", fakeHookSecret)
	c := leakCase("secrets/leak")
	s := NewSuite(Product{Name: "P"}, Cases(c))
	const spec = "sxmem://x"
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: filepath.Join(t.TempDir(), "abs"), Store: spec, Launcher: startLeak(t)}); err == nil ||
		!strings.Contains(err.Error(), "a stored run's folder is a relative path") {
		t.Fatalf("an absolute run folder can't name a stored run: %v", err)
	}
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: "runs/leak", Store: spec, Launcher: startLeak(t)}); err != nil {
		t.Fatal(err)
	}
	names := m.Names()
	joined := strings.Join(names, "\n")
	for _, want := range []string{"runs/leak/record.json", "runs/leak/verdict.json", "runs/leak/turns/"} {
		if !strings.Contains(joined, want) {
			t.Errorf("not uploaded: %s\n%s", want, joined)
		}
	}
	for _, never := range []string{"proxy.json", "passed-tokens.json", "/work/", "/home/", "/bin/"} {
		if strings.Contains(joined, never) {
			t.Errorf("uploaded %s:\n%s", never, joined)
		}
	}
	forms := append(redact.Forms(fakeHookSecret), redact.Forms(fakePassedToken)...)
	for _, n := range names {
		b := m.Object(n)
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				t.Errorf("%s holds a real value", n)
			}
		}
	}

	var out bytes.Buffer
	st, err := checkStore(spec, "runs")
	if err != nil {
		t.Fatal(err)
	}
	if err := measure.RunReportFrom(context.Background(), &out, measured(s.lower()), st, []string{"runs"}, measure.ReportOptions{GroupBy: "case"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "secrets/leak") {
		t.Errorf("report:\n%s", out.String())
	}

	// judge -store: a fresh folder is fetched, judged and its verdict written back.
	t.Chdir(t.TempDir())
	before, _ := m.ReadFile(context.Background(), "runs/leak", "verdict.json")
	v, _, err := judgeRun(s.lower(), c.ID, "runs/leak", judgeOptions{Store: spec, Launcher: startLeak(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("runs", "leak", "record.json")); err != nil {
		t.Fatalf("not fetched: %v", err)
	}
	after, _ := m.ReadFile(context.Background(), "runs/leak", "verdict.json")
	if bytes.Equal(before, after) || len(v.Assertions) == 0 {
		t.Errorf("the new verdict wasn't written back")
	}
}

// -locks holds Case.Exclusive in the opened locker for the run, and releases it.
func TestRunTakesExclusiveLeases(t *testing.T) {
	lk := memLockerFor(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	held := false
	c := Case{ID: "ex/one", Exclusive: []string{"acme-sandbox-account"},
		Wordings: []Wording{{ID: "w", Text: "Do it."}},
		Drive: func(d *Driver) {
			d.Start()
			held = lk.Held() == 1
		},
		Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Locks: "sxmem://x", Launcher: l}); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Error("the lease wasn't held during the run")
	}
	if n := lk.Held(); n != 0 {
		t.Errorf("%d locks weren't released", n)
	}
}

// A command's cases use the locker it opened once: a case doesn't open -locks again.
func TestRunCaseUsesTheOpenedLocker(t *testing.T) {
	memLockerFor(t)
	old := cli.OpenLocker
	opened := 0
	cli.OpenLocker = func(spec string) (lock.Locker, error) { opened++; return lock.Open(spec) }
	defer func() { cli.OpenLocker = old }()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	c := Case{ID: "ex/opened", Wordings: []Wording{{ID: "w", Text: "Do it."}},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	if _, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Locks: "sxmem://x",
		LockerOpen: true, Launcher: l}); err != nil {
		t.Fatal(err)
	}
	if opened != 0 {
		t.Errorf("-locks opened %d times by the case", opened)
	}
}
