package llm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/verdict"
)

type nopJudge struct{ Key }

func (nopJudge) Name() string                                        { return "sxtest" }
func (nopJudge) Model() string                                       { return "m" }
func (nopJudge) CheckAuth() error                                    { return nil }
func (nopJudge) Grade(_ context.Context, _, _ string) verdict.Sample { return verdict.Sample{} }

// A provider registered twice panics; its OutputRoom is MaxOutputTokens'; one an unlinked
// integration provides is refused with its import, and the providers' help names it.
func TestProviderRegistry(t *testing.T) {
	Register(&Provider{Name: "sxtest", DefaultModel: "m", OutputRoom: 7, Judge: func(Config, Key) JudgeProvider { return nopJudge{} }})
	t.Cleanup(func() { Unregister("sxtest") })
	if _, err := NewJudge(Config{Provider: "sxtest"}); err != nil || MaxOutputTokens("sxtest", 10) != 17 || !Registered("sxtest") {
		t.Errorf("%v %d", err, MaxOutputTokens("sxtest", 10))
	}
	unlinkedProviders["sxunlinked"] = "sxpkg"
	t.Cleanup(func() { delete(unlinkedProviders, "sxunlinked") })
	for _, err := range []error{CheckProvider("sxunlinked"), func() error { _, err := NewJudge(Config{Provider: "sxunlinked"}); return err }(),
		func() error { _, err := NewText(Config{Provider: "sxunlinked"}); return err }()} {
		if !errors.Is(err, optin.ErrUnlinked) || !strings.Contains(err.Error(), "the sxunlinked provider needs the sxpkg integration") {
			t.Errorf("%v", err)
		}
	}
	if u := ProvidersUsage(nil); !strings.Contains(u, "sxtest") || !strings.Contains(u, "sxunlinked with integrations/sxpkg") {
		t.Errorf("usage %q", u)
	}
	defer func() {
		if recover() == nil {
			t.Error("a second registration didn't panic")
		}
	}()
	Register(&Provider{Name: "sxtest", Judge: func(Config, Key) JudgeProvider { return nopJudge{} }})
}
