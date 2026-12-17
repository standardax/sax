// Drive's follow-up turns as the manifest words them: read from the suite's source, not run.

package srcscan

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// FollowUp is a turn Drive takes only on some replies: an `if` in Drive (or the suite code it
// calls) whose body only sends turns with literal text.
type FollowUp struct {
	// When is the condition in words, from the doc comment of the suite function it calls
	// ("askedLevel holds when a reply asks …"); "" when it can't be read.
	When  string `json:"when,omitempty"`
	Kind  string `json:"kind"` // say, hint, ask
	Text  string `json:"text"`
	Where string `json:"where,omitempty"`
	// Note says why the text sent isn't the author's own, or why it is ("" for neither): a config
	// suite's follow-up that runs when a check fails sends a neutral text unless it asserts.
	Note string `json:"note,omitempty"`

	// Name is the turn's name ("" for none), and Stage says it's a planned stage of the task (a
	// config's say that doesn't run on a check failing or on the agent asking): a try-it turn. A
	// check proved only by the API's answer must be limited to such a turn (sax's proof warning).
	// Neither is in the manifest.
	Name  string `json:"-"`
	Stage bool   `json:"-"`
}

// turnMethods are Session's methods that send a turn, and Handover, which changes what the agent
// holds from the next one.
var turnMethods = map[string]string{"Say": "say", "Hint": "hint", "Ask": "ask", "Handover": "handover"}

// DriveFollowUps reads Drive's follow-up turns from the source: each branch (if, switch, for,
// select) in Drive and the suite code it calls that sends a turn. A plain `if <cond> { s.Say("…")
// }` whose condition a suite function's doc comment words is a FollowUp; any other is counted in
// unread. Branches that send no turn (a helper's loops) aren't follow-ups.
func (p *Pkg) DriveFollowUps(c *Case) (ups []FollowUp, unread int) {
	if c == nil || c.drive == nil {
		return nil, 0
	}
	for _, it := range p.walk(p.rootNode(c.drive), p.followCode, nil) {
		ast.Inspect(it.node, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt:
			default:
				return true
			}
			if !sendsTurn(n) {
				return true
			}
			if fu, ok := p.simpleFollowUp(n); ok {
				ups = append(ups, fu...)
			} else {
				unread++
			}
			return false // what's inside is part of this branch
		})
	}
	return ups, unread
}

// sendsTurn is whether n holds a call of a turn method.
func sendsTurn(n ast.Node) bool {
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		if call, ok := m.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && turnMethods[sel.Sel.Name] != "" {
				found = true
			}
		}
		return !found
	})
	return found
}

// simpleFollowUp words `if <cond> { s.Hint("…", …) … }` (no init, no else, only turns with
// constant text) whose condition it can read.
func (p *Pkg) simpleFollowUp(n ast.Node) ([]FollowUp, bool) {
	st, ok := n.(*ast.IfStmt)
	if !ok || st.Init != nil || st.Else != nil || len(st.Body.List) == 0 {
		return nil, false
	}
	when := p.condWords(st.Cond)
	if when == "" {
		return nil, false
	}
	var out []FollowUp
	for _, s := range st.Body.List {
		es, ok := s.(*ast.ExprStmt)
		if !ok {
			return nil, false
		}
		call, ok := es.X.(*ast.CallExpr)
		if !ok {
			return nil, false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || turnMethods[sel.Sel.Name] == "" || sel.Sel.Name == "Handover" || len(call.Args) == 0 {
			return nil, false
		}
		text, ok := p.stringConst(call.Args[0])
		if !ok {
			return nil, false
		}
		out = append(out, FollowUp{When: when, Kind: turnMethods[sel.Sel.Name], Text: text, Where: p.pos(st.Pos())})
	}
	return out, true
}

// condWords words a condition: a call of a suite function whose doc comment says when it holds
// ("<name> holds when …", "<name> reports whether …"), or its negation; "" otherwise.
func (p *Pkg) condWords(e ast.Expr) string {
	neg := false
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.NOT {
		neg, e = true, u.X
	}
	for {
		pe, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = pe.X
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return ""
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return ""
	}
	fn, ok := p.info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() != p.pkg {
		return ""
	}
	decl, ok := p.decls[fn].(*ast.FuncDecl)
	if !ok {
		return ""
	}
	doc := p.docAbove(decl.Pos())
	for _, verb := range []string{" holds when ", " is true when ", " returns true when ", " reports whether "} {
		rest, ok := strings.CutPrefix(doc, id.Name+verb)
		if !ok {
			continue
		}
		if i := strings.IndexAny(rest, ":;."); i > 0 {
			rest = rest[:i]
		}
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return ""
		}
		if neg {
			return "unless " + rest
		}
		return "if " + rest
	}
	return ""
}

// docAbove is the // comment block right above pos, its lines joined by spaces.
func (p *Pkg) docAbove(pos token.Pos) string {
	at := p.fset.Position(pos)
	b := p.src[at.Filename]
	if at.Offset > len(b) {
		return ""
	}
	lines := strings.Split(string(b[:at.Offset]), "\n")
	lines = lines[:len(lines)-1] // the declaration's own line, up to pos
	var doc []string
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(l, "//") {
			break
		}
		doc = append([]string{strings.TrimSpace(strings.TrimPrefix(l, "//"))}, doc...)
	}
	return strings.Join(doc, " ")
}
