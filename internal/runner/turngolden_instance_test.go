package runner

import (
	"context"
	"time"
)

// The rest of sandbox.Instance for TestTurnGolden's recordingSandbox, which no session calls.

func (s *recordingSandbox) CopyOutOmitting(context.Context, string, string, func(string) bool) error {
	return nil
}
func (s *recordingSandbox) CopySkipped() int                               { return 0 }
func (s *recordingSandbox) KillProcesses(context.Context) error            { return nil }
func (s *recordingSandbox) StopProxy(context.Context, time.Duration) error { return nil }
func (s *recordingSandbox) WriteHostSpend(context.Context, []byte) error   { return nil }
