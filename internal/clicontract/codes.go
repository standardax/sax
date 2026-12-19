package clicontract

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The types of Error.
const (
	TypeConfig    = "config"
	TypeUsage     = "usage"
	TypeEnv       = "env"
	TypeRefused   = "refused"
	TypeRun       = "run"
	TypeThreshold = "threshold"
	TypeApproval  = "approval"
)

// Types are every Error type.
var Types = []string{TypeConfig, TypeUsage, TypeEnv, TypeRefused, TypeRun, TypeThreshold, TypeApproval}

// Code is one registered error code: its type, its exit code and what it means
// (docs/check/errors.md lists every one).
type Code struct {
	Code    string
	Type    string
	Exit    int
	Meaning string
}

// Codes are the registered codes, by family: E- (the environment), U- (usage), R- (refusals), T-
// (thresholds). The config's own V- codes are its findings' (internal/configv2): any V- code is a
// config error, exit 2 (ConfigCode), without a row here.
var Codes = []Code{
	{"E-DOCKER", TypeEnv, 1, "Docker isn't running, isn't reachable or is too old for a run's network."},
	{"E-IMAGE", TypeEnv, 1, "An image the run needs isn't built or can't be pulled."},
	{"E-KEY-NOT-SET", TypeEnv, 1, "A key the config or a harness names isn't set in the environment."},
	{"E-KEY-UNRESOLVED", TypeEnv, 1, "A key reference (op://, gcpsm:// or the like) didn't resolve."},
	{"E-PROXY", TypeEnv, 1, "sax's proxy didn't build or start."},
	{"E-NETWORK", TypeEnv, 1, "The network a run needs couldn't be reached or made."},
	{"U-FLAG", TypeUsage, 2, "A flag is unknown, or its value isn't one it takes."},
	{"U-ARGS", TypeUsage, 2, "The command's arguments are missing, extra or malformed."},
	{"U-COMMAND", TypeUsage, 2, "The command isn't one sax has."},
	{"U-NO-CONFIG", TypeUsage, 2, "The command needs a config (sax.yaml), and none was found or named."},
	{"U-CONFLICT", TypeUsage, 2, "Two flags or arguments can't be given together."},
	{"U-NEEDS-HARNESS", TypeUsage, 2, "A `--full` run needs `--harness`: the harnesses whose keys are set are listed."},
	{"U-NEEDS-CAP", TypeUsage, 2, "A paid command needs `--max-usd <cap>`: the estimated range is named."},
	{"U-NOT-COMPARABLE", TypeUsage, 2, "`sax report --compare` refused two runs: a pick prompt asked in other words, or no stage or pick cell in common."},
	{"R-APPROVAL", TypeApproval, 2, "A person's answer is needed (the spend question, an approval code, an accountless run, custom prices): `data.approval` holds the notice and the flags that answer it."},
	{"R-LIVE", TypeApproval, 2, "A live key needs its notice read and answered: `data.approval` holds the notice and the flags that answer it."},
	{"R-CAP", TypeRefused, 3, "A cap stopped the command (`--max-usd 0`, the cap reached, or the spend question answered no at a terminal): nothing past it ran."},
	{"T-FAIL-ON", TypeThreshold, 4, "A `--fail-on` threshold broke."},
	{"T-UNJUDGED", TypeThreshold, 5, "`--fail-on` couldn't judge: too few attempts were graded (`--min-graded`)."},
}

// configCodeRE is a config finding's error code (internal/configv2).
var configCodeRE = regexp.MustCompile(`^V-[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*$`)

// ConfigCode is the code every V- finding code has: type config, exit 2.
var ConfigCode = Code{Code: "V-*", Type: TypeConfig, Exit: 2, Meaning: "The config has an error: the code is the finding's (`sax help config`)."}

// LookupCode is code's registration: a registered code's row, ConfigCode's type and exit for any
// V- code, and false for anything else.
func LookupCode(code string) (Code, bool) {
	if i := slices.IndexFunc(Codes, func(c Code) bool { return c.Code == code }); i >= 0 {
		return Codes[i], true
	}
	if configCodeRE.MatchString(code) {
		c := ConfigCode
		c.Code = code
		return c, true
	}
	return Code{}, false
}

// NewError is the Error for a registered code, its type and exit from the registry. It panics on
// a code that isn't registered: a code is added to Codes (and docs/check/errors.md) before use.
func NewError(code, message, where string, hints ...string) *Error {
	c, ok := LookupCode(code)
	if !ok {
		panic(fmt.Sprintf("clicontract: error code %q isn't registered (codes.go)", code))
	}
	if hints == nil {
		hints = []string{}
	}
	return &Error{Type: c.Type, Code: code, Message: message, Where: where, Hints: hints, Exit: c.Exit}
}

// RunError is a run's own failure, exit 1: no code names it.
func RunError(message string, hints ...string) *Error {
	if hints == nil {
		hints = []string{}
	}
	return &Error{Type: TypeRun, Message: message, Hints: hints, Exit: 1}
}

// checkError reports what makes e an error no envelope may carry: an unknown type, an
// unregistered code, a type or exit other than its code's, or a code missing on any but a run's.
func checkError(e *Error) error {
	if !slices.Contains(Types, e.Type) {
		return fmt.Errorf("error type %q isn't one of %s", e.Type, strings.Join(Types, ", "))
	}
	if e.Code == "" {
		if e.Type != TypeRun {
			return fmt.Errorf("a %s error needs a code", e.Type)
		}
		if e.Exit == 0 {
			return fmt.Errorf("a run error exits nonzero")
		}
		return nil
	}
	c, ok := LookupCode(e.Code)
	switch {
	case !ok:
		return fmt.Errorf("error code %q isn't registered (codes.go)", e.Code)
	case c.Type != e.Type || c.Exit != e.Exit:
		return fmt.Errorf("error %s is type %s, exit %d; its registration says %s, exit %d", e.Code, e.Type, e.Exit, c.Type, c.Exit)
	}
	return nil
}
