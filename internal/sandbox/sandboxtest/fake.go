package sandboxtest

import (
	"context"
	"io/fs"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// Fake is a sandbox.Instance that does nothing: a test's stand-in embeds it and defines only the
// methods it cares about. Exec succeeds with no output, the copies copy nothing and skip
// nothing, no proxy file exists, and Kill, KillProcesses, StopProxy, WriteHostSpend and Stop
// succeed. A stand-in whose CopyOut writes files defines CopyOutOmitting too (CopyOut, ignoring
// omit, is enough: the runner prunes what a copy wrote anyway), or its snapshots stay empty.
type Fake struct{}

var _ sandbox.Instance = Fake{}

// Exec succeeds with no output.
func (Fake) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// CopyIn copies nothing.
func (Fake) CopyIn(context.Context, string, string) error { return nil }

// CopyOut copies nothing.
func (Fake) CopyOut(context.Context, string, string) error { return nil }

// CopyOutOmitting copies nothing.
func (Fake) CopyOutOmitting(context.Context, string, string, func(string) bool) error {
	return nil
}

// CopySkipped is 0.
func (Fake) CopySkipped() int { return 0 }

// ReadProxyFile finds no file: fs.ErrNotExist.
func (Fake) ReadProxyFile(context.Context, string) ([]byte, error) {
	return nil, fs.ErrNotExist
}

// Kill succeeds.
func (Fake) Kill(context.Context) error { return nil }

// KillProcesses succeeds.
func (Fake) KillProcesses(context.Context) error { return nil }

// StopProxy succeeds.
func (Fake) StopProxy(context.Context, time.Duration) error { return nil }

// WriteHostSpend drops b.
func (Fake) WriteHostSpend(context.Context, []byte) error { return nil }

// Stop succeeds.
func (Fake) Stop(context.Context) error { return nil }
