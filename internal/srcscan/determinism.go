// The determinism analyzer: what Drive and Check may not reach, and assertions under a condition that reads the record.

package srcscan

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// forbidden says what a reference to path.name does that Drive and Check may not, or "".
func forbidden(path, name string) string {
	switch path {
	case "time":
		switch name {
		case "Now", "Since", "Until", "Sleep", "After", "Tick", "NewTimer", "NewTicker", "AfterFunc":
			return "reads the clock"
		case "Local", "LoadLocation":
			return "reads the host"
		}
	case "context":
		switch name {
		case "WithTimeout", "WithDeadline", "WithTimeoutCause", "WithDeadlineCause":
			return "reads the clock"
		}
	case "runtime":
		switch name {
		case "NumCPU", "NumGoroutine", "GOMAXPROCS", "ReadMemStats", "NumCgoCall", "GC", "Gosched", "LockOSThread":
			return "reads the host"
		case "Goexit":
			return "ends the process"
		}
	case "log":
		if strings.HasPrefix(name, "Fatal") || strings.HasPrefix(name, "Panic") {
			return "ends the process"
		}
	case "fmt":
		if strings.HasPrefix(name, "Scan") {
			return "reads the host"
		}
	case "flag":
		switch name {
		case "Parse", "Parsed", "Args", "Arg", "NArg", "NFlag", "Visit", "VisitAll", "Lookup", "CommandLine":
			return "reads the host"
		}
	case "crypto/tls":
		switch name {
		case "Dial", "DialWithDialer", "Listen", "NewListener":
			return "uses the network"
		}
	case "net/http/httptest":
		switch name {
		case "NewServer", "NewTLSServer", "NewUnstartedServer":
			return "uses the network"
		}
	case "database/sql", "log/syslog", "plugin", "unsafe":
		return "reaches outside the process"
	case "math/rand", "math/rand/v2", "crypto/rand":
		return "uses randomness"
	case "os":
		switch name {
		case "Exit":
			return "ends the process"
		case "Getenv", "LookupEnv", "Environ", "ExpandEnv", "Setenv", "Unsetenv", "Clearenv":
			return "reads the environment"
		case "Args", "Stdin", "Getpid", "Getppid", "Getuid", "Geteuid", "Getgid", "Getegid", "Getgroups", "Hostname",
			"Executable", "Getpagesize", "FindProcess", "StartProcess":
			return "reads the host"
		case "ReadFile", "Open", "OpenFile", "Create", "CreateTemp", "MkdirTemp", "ReadDir", "Stat", "Lstat", "Getwd",
			"Chdir", "UserHomeDir", "UserConfigDir", "UserCacheDir", "TempDir", "DirFS", "Readlink", "WriteFile", "Mkdir",
			"MkdirAll", "Remove", "RemoveAll", "Rename", "Chmod", "Chown", "Lchown", "Chtimes", "Symlink", "Link",
			"Truncate", "SameFile", "NewFile", "Pipe", "CopyFS", "OpenRoot", "OpenInRoot":
			return "touches the host filesystem"
		}
	case "io/ioutil":
		switch name {
		case "ReadFile", "ReadDir", "WriteFile", "TempDir", "TempFile":
			return "touches the host filesystem"
		}
	case "path/filepath":
		switch name {
		case "Glob", "Walk", "WalkDir", "EvalSymlinks", "Abs":
			return "touches the host filesystem"
		}
	case "os/exec", "syscall", "os/signal", "os/user":
		return "reaches outside the process"
	case "net":
		switch name {
		case "ParseIP", "ParseCIDR", "IP", "IPv4", "IPv4Mask", "IPNet", "IPMask", "CIDRMask", "SplitHostPort",
			"JoinHostPort", "ParseMAC", "HardwareAddr",
			// Its error types and values: reading an error reaches nothing.
			"Error", "OpError", "DNSError", "AddrError", "ParseError", "InvalidAddrError", "UnknownNetworkError",
			"DNSConfigError", "ErrClosed", "ErrWriteToConnected":
			return ""
		}
		return "uses the network"
	case "net/http":
		if strings.HasPrefix(name, "Status") || strings.HasPrefix(name, "Method") || strings.HasPrefix(name, "Err") {
			return ""
		}
		switch name {
		case "CanonicalHeaderKey", "Header", "TimeFormat", "ParseTime", "DetectContentType", "ParseHTTPVersion", "Cookie", "NoBody":
			return ""
		}
		return "uses the network"
	case "net/rpc", "net/smtp", "net/http/httputil", "net/http/cookiejar", "net/http/httptrace", "net/rpc/jsonrpc":
		return "uses the network"
	}
	return ""
}

// detIssue is one forbidden use, wherever several roots reach it.
type detIssue struct {
	at    string
	what  string // "reads the clock (time.Now)"
	roles []string
	via   []string
}

// Analysis is the analyzer's result: findings fail validate, warnings don't.
type Analysis struct {
	Findings, Warnings []string
}

// Empty reports whether the analyzer found nothing.
func (a *Analysis) Empty() bool { return len(a.Findings) == 0 && len(a.Warnings) == 0 }

// Analyze checks every case's Drive and Check, and every baseline, in the suite's
// source.
func (p *Pkg) Analyze() Analysis {
	issues := map[string]*detIssue{}
	var order []string
	add := func(at, what, role string, chain []string) {
		key := at + "|" + what
		is := issues[key]
		if is == nil {
			is = &detIssue{at: at, what: what, via: chain}
			issues[key] = is
			order = append(order, key)
		}
		if !inList(is.roles, role) {
			is.roles = append(is.roles, role)
		}
		if len(chain) < len(is.via) {
			is.via = chain
		}
	}
	dots := p.dotImports()
	sels := map[*ast.Ident]bool{} // a selector's name: never a dot-imported identifier
	visitor := func(role string) func(n ast.Node, chain []string) {
		return func(n ast.Node, chain []string) {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				sels[n.Sel] = true
				if p.typeSels[n] {
					break // a type's name (sql.NullString, http.Request, net.Addr) reaches nothing
				}
				if path := p.importOf(n.X); path != "" {
					if what := forbidden(path, n.Sel.Name); what != "" {
						add(p.pos(n.Pos()), fmt.Sprintf("%s (%s.%s)", what, n.X.(*ast.Ident).Name, n.Sel.Name), role, chain)
					}
				}
			case *ast.Ident:
				// A dot import's names resolve to nothing against the stand-in packages.
				if sels[n] || p.info.Uses[n] != nil || p.info.Defs[n] != nil {
					break
				}
				for _, path := range dots[p.fset.Position(n.Pos()).Filename] {
					if what := forbidden(path, n.Name); what != "" {
						add(p.pos(n.Pos()), fmt.Sprintf("%s (%s, dot-imported from %s)", what, n.Name, path), role, chain)
					}
				}
			case *ast.CallExpr:
				// sync.WaitGroup.Go, errgroup.Group.Go and the like start goroutines.
				// A method the suite declares itself is analyzed as its own code instead.
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Go" || sel.Sel.Name == "TryGo") && p.importOf(sel.X) == "" && !p.ownMethod(sel) {
					add(p.pos(n.Pos()), fmt.Sprintf("starts a goroutine (%s.%s)", types.ExprString(sel.X), sel.Sel.Name), role, chain)
				}
			case *ast.GoStmt:
				add(p.pos(n.Pos()), "starts a goroutine", role, chain)
			}
		}
	}
	var warnings []string
	warned := map[string]bool{}
	asserts := map[ast.Node]bool{}
	type rootDef struct {
		role string
		expr ast.Expr
	}
	var roots []rootDef
	for _, c := range p.cases {
		id := c.id
		if id == "" {
			at := token.NoPos
			if c.lit != nil {
				at = c.lit.Pos()
			} else if c.drive != nil {
				at = c.drive.Pos()
			} else if c.check != nil {
				at = c.check.Pos()
			}
			id = "the case at " + p.pos(at)
		}
		if c.drive != nil {
			roots = append(roots, rootDef{"Drive of " + id, c.drive})
		}
		if c.check != nil {
			roots = append(roots, rootDef{"Check of " + id, c.check})
		}
	}
	for _, b := range p.bases {
		roots = append(roots, rootDef{fmt.Sprintf("baseline %q", b.name), b.check})
	}
	for _, rt := range roots {
		root := p.rootNode(rt.expr)
		reach := p.walk(root, p.followCode, visitor(rt.role))
		if strings.HasPrefix(rt.role, "Drive") {
			continue
		}
		initsWalked := false // per root: each Check reading an init-set variable is named in init's findings
		for _, w := range p.packageVarReads(rt.role, reach, &initsWalked, visitor) {
			if !warned[w] {
				warned[w] = true
				warnings = append(warnings, w)
			}
		}
		for _, it := range reach {
			// A Check written as a function literal may loop or branch on what it captured from
			// the code that built the case (the case's config): that's fixed for the case.
			var fixed func(v *types.Var) bool
			if fl, ok := root.(*ast.FuncLit); ok && it.node == root {
				captured := func(v *types.Var) bool {
					return (v.Pos() < fl.Pos() || v.Pos() >= fl.End()) && !p.mutated[v]
				}
				derived := p.configVars(fl, captured)
				fixed = func(v *types.Var) bool { return captured(v) || derived[v] }
			}
			for _, w := range append(p.assertionsUnderControl(it.node, asserts, fixed), p.assertionsAfterReturn(it.node, asserts, fixed)...) {
				if !warned[w] {
					warned[w] = true
					warnings = append(warnings, w)
				}
			}
		}
	}
	var out Analysis
	for _, key := range order {
		is := issues[key]
		via := ""
		if len(is.via) > 0 {
			via = " via " + strings.Join(is.via, " → ")
		}
		out.Findings = append(out.Findings, fmt.Sprintf("%s: %s, reached from %s%s; Drive and Check must be functions of the record: do this in Reset, Grade or Cleanup",
			is.at, is.what, joinOr(is.roles, "and"), via))
	}
	sort.Strings(warnings)
	out.Warnings = warnings
	return out
}

// packageVarReads warns about a Check's reads of package variables a function assigns: what
// Check reads from them can differ between the run and sax judge (Drive set it). One init
// assigns is walked with Check's rules instead (once: walked), so what it reads from the host is
// a finding.
func (p *Pkg) packageVarReads(role string, reach []reached, walked *bool, visitor func(role string) func(n ast.Node, chain []string)) []string {
	var out []string
	for _, it := range reach {
		ast.Inspect(it.node, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			v, ok := p.info.Uses[id].(*types.Var)
			if !ok || v.Parent() != p.pkg.Scope() {
				return true
			}
			switch fn := p.assigned[v]; fn {
			case "":
			case "init":
				if !*walked {
					*walked = true
					for _, in := range p.inits() {
						p.walk(in, p.followCode, visitor(role+" (through init, which sets "+v.Name()+")"))
					}
				}
			default:
				out = append(out, fmt.Sprintf("%s: %s reads the package variable %s, which %s assigns: it can differ between the run and sax judge, so Check must read the record instead", p.pos(id.Pos()), role, v.Name(), fn))
			}
			return true
		})
	}
	return out
}

// configVars are the variables a Check literal defines only from values fixed for the case
// (captured ones, as captured says, package-level ones, constants, and other such variables):
// range variables over them, := and var from them, and a type switch's variable over them. Such a
// variable is never assigned again (noteMutations), so a condition on it is fixed for the case too:
// `for _, rb := range rubrics { switch rb.name { ... } }`.
func (p *Pkg) configVars(fl *ast.FuncLit, captured func(*types.Var) bool) map[*types.Var]bool {
	from := map[*types.Var][]ast.Node{} // each variable's sources (none: its zero value)
	blocked := map[*types.Var]bool{}    // assigned by a := that redeclares it
	define := func(id ast.Expr, src ast.Node) {
		ident, ok := id.(*ast.Ident)
		if !ok || ident.Name == "_" {
			return
		}
		if v, ok := p.info.Defs[ident].(*types.Var); ok {
			if _, seen := from[v]; !seen {
				from[v] = nil
			}
			if src != nil {
				from[v] = append(from[v], src)
			}
		} else if v, ok := p.info.Uses[ident].(*types.Var); ok {
			blocked[v] = true
		}
	}
	ast.Inspect(fl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				break
			}
			for i, l := range n.Lhs {
				if len(n.Rhs) == len(n.Lhs) {
					define(l, n.Rhs[i])
				} else if len(n.Rhs) == 1 {
					define(l, n.Rhs[0])
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				if n.Key != nil {
					define(n.Key, n.X)
				}
				if n.Value != nil {
					define(n.Value, n.X)
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				switch {
				case len(n.Values) == len(n.Names):
					define(name, n.Values[i])
				case len(n.Values) == 1:
					define(name, n.Values[0])
				default:
					define(name, nil)
				}
			}
		case *ast.TypeSwitchStmt:
			var x ast.Expr
			switch a := n.Assign.(type) {
			case *ast.AssignStmt:
				if len(a.Rhs) == 1 {
					x = a.Rhs[0]
				}
			case *ast.ExprStmt:
				x = a.X
			}
			for _, st := range n.Body.List {
				if v, ok := p.info.Implicits[st].(*types.Var); ok && x != nil {
					from[v] = []ast.Node{x}
				}
			}
		}
		return true
	})
	fixed := map[*types.Var]bool{}
	for v := range from {
		if !blocked[v] && !p.mutated[v] {
			fixed[v] = true
		}
	}
	is := func(v *types.Var) bool { return captured(v) || fixed[v] }
	for changed := true; changed; {
		changed = false
		for v := range fixed {
			if p.readsLocal(from[v], is) {
				delete(fixed, v)
				changed = true
			}
		}
	}
	return fixed
}

// rootNode is the node to walk for a Drive or Check expression: a function's body, a variable's
// function literal, or the expression itself (a literal, or a call that builds the function).
func (p *Pkg) rootNode(e ast.Expr) ast.Node {
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	if id != nil {
		if obj := p.info.Uses[id]; obj != nil && obj.Pkg() == p.pkg {
			if n := p.followCode(obj); n != nil {
				return n
			}
		}
	}
	return e
}

// isAssertion reports whether call is t.Require or t.Never on a *sax.T (or a local bound to one).
func (p *Pkg) isAssertion(call *ast.CallExpr) bool {
	if id, ok := call.Fun.(*ast.Ident); ok {
		return p.assertFns[p.info.Uses[id]] // req := t.Require; req(...)
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Require" && sel.Sel.Name != "Never") {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && p.tVars[p.info.Uses[id]]
}

// assertingHelper reports whether call calls a suite function that asserts (itself or through
// the functions it calls), and its name.
func (p *Pkg) assertingHelper(call *ast.CallExpr, memo map[ast.Node]bool) (string, bool) {
	var id *ast.Ident
	switch f := call.Fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	}
	if id == nil {
		return "", false
	}
	obj := p.info.Uses[id]
	if obj == nil || obj.Pkg() != p.pkg {
		return "", false
	}
	body := p.followCode(obj)
	if body == nil {
		return "", false
	}
	if v, ok := memo[body]; ok {
		return obj.Name(), v
	}
	memo[body] = false // a cycle doesn't assert by itself
	found := false
	p.walk(body, p.followCode, func(n ast.Node, _ []string) {
		if c, ok := n.(*ast.CallExpr); ok && p.isAssertion(c) {
			found = true
		}
	})
	memo[body] = found
	return obj.Name(), found
}

// assertionsUnderControl warns about assertions (or calls to helpers that assert) in the body of
// an if, switch or for whose condition reads a local value.
func (p *Pkg) assertionsUnderControl(node ast.Node, memo map[ast.Node]bool, fixed func(*types.Var) bool) []string {
	var out []string
	var stack []ast.Node
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		what := ""
		if p.isAssertion(call) {
			switch f := call.Fun.(type) {
			case *ast.SelectorExpr:
				what = fmt.Sprintf("%s.%s", f.X.(*ast.Ident).Name, f.Sel.Name)
			case *ast.Ident: // req := t.Require
				what = f.Name + " (t.Require or t.Never)"
			}
		} else if name, ok := p.assertingHelper(call, memo); ok {
			what = name + ", which asserts,"
		}
		if what == "" {
			return true
		}
		for i := len(stack) - 2; i >= 0; i-- {
			kind, cond := p.control(stack[i], call.Pos())
			if kind == "" || !p.readsLocal(cond, fixed) {
				continue
			}
			out = append(out, fmt.Sprintf("%s: %s inside the %s at %s, whose condition depends on the run: the manifest can't show when it applies and validation can't prove it; use t.Branch or t.Switch",
				p.pos(call.Pos()), what, kind, p.pos(stack[i].Pos())))
			break
		}
		return true
	})
	return out
}

// assertionsAfterReturn warns about assertions that follow, in the same block, an if whose
// condition reads a local value and whose body returns: like an assertion inside the if's else,
// whether it applies depends on the run.
func (p *Pkg) assertionsAfterReturn(node ast.Node, memo map[ast.Node]bool, fixed func(*types.Var) bool) []string {
	var out []string
	ast.Inspect(node, func(n ast.Node) bool {
		b, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		var guard *ast.IfStmt
		for _, st := range b.List {
			if guard != nil {
				ast.Inspect(st, func(x ast.Node) bool {
					call, ok := x.(*ast.CallExpr)
					if !ok {
						return true
					}
					what := ""
					if p.isAssertion(call) {
						what = "an assertion"
					} else if name, ok := p.assertingHelper(call, memo); ok {
						what = name + ", which asserts,"
					}
					if what != "" {
						out = append(out, fmt.Sprintf("%s: %s after the early return at %s, whose condition depends on the run: the manifest can't show when it applies and validation can't prove it; use t.Branch or t.Switch",
							p.pos(call.Pos()), what, p.pos(guard.Pos())))
					}
					return true
				})
				continue
			}
			if is, ok := st.(*ast.IfStmt); ok && is.Else == nil && len(is.Body.List) > 0 {
				if _, ret := is.Body.List[len(is.Body.List)-1].(*ast.ReturnStmt); ret && p.readsLocal([]ast.Node{is.Init, is.Cond}, fixed) {
					guard = is
				}
			}
		}
		return true
	})
	return out
}

// control says whether n is an if, switch or for statement whose body holds pos, and the
// expressions that control it.
func (p *Pkg) control(n ast.Node, pos token.Pos) (string, []ast.Node) {
	in := func(b ast.Node) bool { return b != nil && pos >= b.Pos() && pos < b.End() }
	switch s := n.(type) {
	case *ast.IfStmt:
		if in(s.Body) || (s.Else != nil && in(s.Else)) {
			return "if", []ast.Node{s.Init, s.Cond}
		}
	case *ast.SwitchStmt:
		if in(s.Body) {
			return "switch", []ast.Node{s.Init, s.Tag, s.Body}
		}
	case *ast.TypeSwitchStmt:
		if in(s.Body) {
			return "switch", []ast.Node{s.Init, s.Assign}
		}
	case *ast.ForStmt:
		if in(s.Body) {
			return "for", []ast.Node{s.Init, s.Cond, s.Post}
		}
	case *ast.RangeStmt:
		if in(s.Body) {
			return "for", []ast.Node{s.X}
		}
	}
	return "", nil
}

// readsLocal reports whether any of the expressions reads a variable that isn't package-level
// (a parameter such as the record, or a value computed in the function), nor fixed (when fixed
// isn't nil). A switch's case expressions count, but not the statements under them.
func (p *Pkg) readsLocal(nodes []ast.Node, fixed func(*types.Var) bool) bool {
	found := false
	for _, n := range nodes {
		if n == nil {
			continue
		}
		if body, ok := n.(*ast.BlockStmt); ok {
			for _, st := range body.List {
				if cc, ok := st.(*ast.CaseClause); ok {
					for _, e := range cc.List {
						found = found || p.readsLocal([]ast.Node{e}, fixed)
					}
				}
			}
			continue
		}
		ast.Inspect(n, func(x ast.Node) bool {
			if id, ok := x.(*ast.Ident); ok {
				if v, ok := p.info.Uses[id].(*types.Var); ok && !v.IsField() && v.Parent() != nil && v.Parent() != p.pkg.Scope() &&
					(fixed == nil || !fixed(v)) {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// dotImports are each file's dot-imported packages (import . "time"), by file name.
func (p *Pkg) dotImports() map[string][]string {
	out := map[string][]string{}
	for _, f := range p.files {
		name := p.fset.Position(f.Pos()).Filename
		for _, im := range f.Imports {
			if im.Name != nil && im.Name.Name == "." {
				out[name] = append(out[name], strings.Trim(im.Path.Value, `"`))
			}
		}
	}
	return out
}
