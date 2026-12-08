package sax

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/suite"
)

// What sax hands internal/runner: the world as plain data, and offline Exec wired into the record
// Check reads.

// credSpec is a credential as the runner takes it.
func credSpec(c Credential) runner.CredentialSpec {
	s := runner.CredentialSpec{Name: c.Name, Secrets: c.Secrets, AgentEnv: c.AgentEnv, AgentTemplate: c.AgentTemplate,
		PlaceholderLike: c.PlaceholderLike, Placement: c.Placement}
	switch f := c.Flow.(type) {
	case nil, StaticKey:
		s.Flow = runner.FlowStatic
	case ClientCredentials:
		s.Flow = runner.FlowClientCredentials
		spec := f.TokenURL.spec()
		s.TokenURL = &spec
		s.PassTokens = f.PassTokens
	case Signing:
		s.Flow = runner.FlowSigning
	case AuthCode:
		s.Flow = runner.FlowAuthCode
		s.Account, s.Scopes, s.PassTokens = accountSpec(f.Account), f.Scopes, f.PassTokens
	case DeviceCode:
		s.Flow = runner.FlowDeviceCode
		s.Account = accountSpec(f.Account)
	case MCPOAuth:
		s.Flow = runner.FlowMCPOAuth
	default:
		s.Flow = fmt.Sprintf("%T", f) // refused by supported, and by the runner
	}
	for _, p := range c.Scope {
		s.Scope = append(s.Scope, p.spec())
	}
	return s
}

// proxyCharges are the case's declared charges as the proxy counts them.
func proxyCharges(cs []Charge) []proxy.Charge {
	var out []proxy.Charge
	for _, c := range cs {
		out = append(out, proxy.Charge{Method: c.Method, To: c.To.spec(), USD: c.USD, PerItem: c.PerItem, PerBody: c.PerBody, PerResponse: c.PerResponse, Unit: c.Unit})
	}
	return out
}

// chargeFindings are what's wrong with a case's vendor spend cap and charges.
func chargeFindings(c Case) []string {
	var out []string
	if !suite.ValidUSD(c.Limits.VendorUSD) {
		out = append(out, c.ID+": Limits.VendorUSD must be zero or more")
	}
	if c.Limits.VendorUSD > 0 && len(c.Limits.Charges) == 0 {
		out = append(out, c.ID+": Limits.VendorUSD caps spend counted with Charges, and the case declares none")
	}
	switch g := c.Limits.GradeVendorUSD; {
	case g < 0 || math.IsNaN(g) || math.IsInf(g, 0):
		out = append(out, c.ID+": Limits.GradeVendorUSD must be zero or more")
	case g > 0 && len(c.Limits.Charges) == 0:
		out = append(out, c.ID+": Limits.GradeVendorUSD caps grading's spend counted with Charges, and the case declares none")
	case g > 0 && c.Grade == nil:
		out = append(out, c.ID+": Limits.GradeVendorUSD is grading's allowance, and the case has no Grade to spend it")
	}

	if !suite.ValidUSD(c.Limits.CaseVendorUSD) {
		out = append(out, c.ID+": Limits.CaseVendorUSD must be zero (none) or more")
	}
	if c.Limits.CaseVendorUSD > 0 && len(c.Limits.Charges) == 0 {
		out = append(out, c.ID+": Limits.CaseVendorUSD caps spend counted with Charges, and the case declares none")
	}
	for i, ch := range c.Limits.Charges {
		if ch.To.host == "" {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] has no pattern (To)", c.ID, i))
		}
		if !suite.ValidUSD(ch.USD) {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] must cost zero or more dollars", c.ID, i))
		}
		if n := countSet(ch.PerItem, ch.PerBody, ch.PerResponse); n > 1 {
			out = append(out, fmt.Sprintf("%s: Limits.Charges[%d] gives more than one of PerItem, PerBody and PerResponse: a charge is priced one way", c.ID, i))
		}
	}
	return out
}

// countSet is how many of ss aren't empty.
func countSet(ss ...string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}

// templateFindings are what's wrong with the world's credential templates: a value holding
// anything but {{.part}}, or naming no part, and a variable another credential or part already
// gives the agent.
func templateFindings(c Case) []string {
	var out []string
	owner := map[string]string{}
	creds := worldCredentials(c.World) // an MCP server's credential too
	for _, cr := range creds {
		for _, part := range slices.Sorted(maps.Keys(cr.AgentEnv)) {
			owner[cr.AgentEnv[part]] = cr.Name
		}
	}
	for _, cr := range creds {
		for _, name := range slices.Sorted(maps.Keys(cr.AgentTemplate)) {
			if _, err := runner.TemplateParts(cr.AgentTemplate[name]); err != nil {
				out = append(out, fmt.Sprintf("%s: credential %s, AgentTemplate %s: %v", c.ID, cr.Name, name, err))
			}
			if o, ok := owner[name]; ok {
				out = append(out, fmt.Sprintf("%s: credential %s, AgentTemplate %s: credential %s already gives the agent %s", c.ID, cr.Name, name, o, name))
			}
			owner[name] = cr.Name
		}
	}
	return out
}

// placementFindings are what's wrong with the world's credential placements: a part Secrets,
// AgentEnv or AgentTemplate names with none, a placement for no such part, a malformed one, one on
// a credential that's never swapped, and a remote MCP server's Header carrying a part in a header
// the part isn't placed in.
func placementFindings(c Case) []string {
	var out []string
	// A remote MCP server's Header carries the parts it names ({{.part}}) as placeholders, so
	// they need a placement too, even when only Setup.Issue sets them.
	headerParts := map[string]map[string]bool{}
	for _, s := range c.World.MCP {
		if s.Credential == nil || s.URL == "" {
			continue
		}
		for _, v := range s.Header {
			ps, _ := runner.TemplateParts(v)
			for _, p := range ps {
				if headerParts[s.Credential.Name] == nil {
					headerParts[s.Credential.Name] = map[string]bool{}
				}
				headerParts[s.Credential.Name][p] = true
			}
		}
	}
	for _, cr := range worldCredentials(c.World) {
		_, signing := cr.Flow.(Signing)
		_, oauth := cr.Flow.(MCPOAuth)
		if signing || oauth {
			if len(cr.Placement) > 0 {
				out = append(out, fmt.Sprintf("%s: credential %s: a %T credential is never swapped by a placement (drop Placement)", c.ID, cr.Name, cr.Flow))
			}
			continue
		}
		parts := maps.Clone(headerParts[cr.Name])
		if parts == nil {
			parts = map[string]bool{}
		}
		for p := range cr.Secrets {
			parts[p] = true
		}
		for p := range cr.AgentEnv {
			parts[p] = true
		}
		for _, t := range cr.AgentTemplate {
			ps, _ := runner.TemplateParts(t)
			for _, p := range ps {
				parts[p] = true
			}
		}
		for _, p := range slices.Sorted(maps.Keys(parts)) {
			if len(cr.Placement[p]) == 0 {
				out = append(out, fmt.Sprintf(`%s: credential %s part %s has no Placement: say where its value goes, e.g. Placement: map[string][]string{%q: {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there`, c.ID, cr.Name, p, p))
			}
		}
		for _, p := range slices.Sorted(maps.Keys(cr.Placement)) {
			if !parts[p] {
				out = append(out, fmt.Sprintf("%s: credential %s: Placement names part %s, which neither Secrets, AgentEnv, AgentTemplate nor an MCP server's Header does", c.ID, cr.Name, p))
			}
			for _, pl := range cr.Placement[p] {
				if err := proxy.CheckPlacement(pl); err != nil {
					out = append(out, fmt.Sprintf("%s: credential %s part %s: %v", c.ID, cr.Name, p, err))
				}
			}
		}
	}
	for _, s := range c.World.MCP {
		cr := s.Credential
		if cr == nil || s.URL == "" {
			continue
		}
		if _, oauth := cr.Flow.(MCPOAuth); oauth {
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(s.Header)) {
			ps, _ := runner.TemplateParts(s.Header[k])
			for _, p := range ps {
				if len(cr.Placement[p]) == 0 || placedInHeader(cr.Placement[p], k) {
					continue // none at all: the finding above
				}
				out = append(out, fmt.Sprintf("%s: MCP server %s: its Header %s carries credential %s part %s, which isn't placed there (add \"header:%s\" to its Placement)", c.ID, s.Name, k, cr.Name, p, k))
			}
		}
	}
	return out
}

// placedInHeader reports whether placements name header k.
func placedInHeader(placements []string, k string) bool {
	for _, pl := range placements {
		if name, ok := strings.CutPrefix(pl, "header:"); ok && strings.EqualFold(name, k) {
			return true
		}
	}
	return false
}

// credSpecs is credSpec over a world's credentials, in declaration order.
func credSpecs(cs []Credential) []runner.CredentialSpec {
	out := make([]runner.CredentialSpec, 0, len(cs))
	for _, c := range cs {
		out = append(out, credSpec(c))
	}
	return out
}

// standInInboxes are addresses for a world's inboxes before a run has made them (validate, the
// manifest's dry run): standInInbox's.
func standInInboxes(w World) map[string]string {
	out := map[string]string{}
	for _, n := range w.Inboxes {
		out[n] = standInInbox(n)
	}
	return out
}

// standInInbox is an inbox's address where no provider made one (validate, the manifest's dry
// run, Fake): <name>@ the default provider's domain, which names no tool.
func standInInbox(name string) string { return name + "@" + inbox.DefaultDomain }

// worldEnv renders World.Env for the runner.
func worldEnv(w World) func(runner.TemplateContext) (map[string]string, error) {
	return func(tc runner.TemplateContext) (map[string]string, error) {
		return renderEnvWith(w, tc.RunID, tc.Inboxes, tc.Services)
	}
}

// offlineConfig is offline Exec's view of a run of c, recorded in r.
func offlineConfig(s *Suite, c Case, runDir, suiteDir, image string, r *rec.Record) runner.OfflineConfig {
	cfg := runner.OfflineConfig{RunDir: runDir, Record: r, CaseID: c.ID, Image: image, WorkDir: agentDir(c.World),
		SuiteDir: suiteDir, Grading: c.Grading, Credentials: credSpecs(c.World.Credentials), RenderEnv: worldEnv(c.World),
		Services: serviceSpecs(c.World)}
	if s != nil {
		cfg.ReferenceLib = s.refLib
	}
	return cfg
}

// installExec wires offline Exec (the runner's) into the record Check reads.
func installExec(r *Record, exec func(runner.ExecSpec) runner.ExecResult) {
	r.execFn = func(cmd []string, c execConfig) ExecResult {
		res := exec(execSpec(cmd, c))
		if res.Note != "" {
			r.note(res.Note)
		}
		return ExecResult{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr, checks: res.Checks, unread: res.ChecksUnread}
	}
}

// execSpec is an Exec's command and options for the runner.
func execSpec(cmd []string, c execConfig) runner.ExecSpec {
	s := runner.ExecSpec{Argv: cmd, Env: c.env, Stdin: c.stdin, Dir: c.dir, Timeout: c.timeout, FreshPlaceholders: c.fresh}
	for _, cr := range c.creds {
		s.Creds = append(s.Creds, cr.Name)
	}
	return s
}

// agentDir is where the agent works in the sandbox: /work, or /work/<Folder> for a RepoGit.
func agentDir(w World) string {
	if w.RepoGit == nil {
		return runner.AgentDir(nil)
	}
	g := runner.GitRepo(*w.RepoGit)
	return runner.AgentDir(&g)
}

// runnerSkills is World.Skills for the runner.
func runnerSkills(skills []Skill) []runner.Skill {
	out := make([]runner.Skill, 0, len(skills))
	for _, s := range skills {
		out = append(out, runner.Skill(s))
	}
	return out
}
