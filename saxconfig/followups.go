package saxconfig

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/template"
	tparse "text/template/parse"

	"github.com/standardax/sax"
)

// checkFollowUpTemplate refuses, at load, a follow-up text (hint, say, ask) sax can't render as
// it renders the wording (sax.Templated): a template that doesn't parse, a {{.k}} that names no
// start var, a range or a named template, a function called wrongly, or {{env}}, {{inbox}},
// {{service}} or {{browser}} naming what the case's world doesn't have. It renders with stand-in values, keyed and keyless
// ({{keyless}}), so neither branch of {{if keyless}} hides an error: no start var holds a list, so a text without range can't grow.
func (l *loader) checkFollowUpTemplate(n *node, text string, vars map[string]bool, world sax.World) {
	if !strings.Contains(text, "{{") {
		return
	}
	keyless := false // rendered both ways below: an error in either branch of {{if keyless}} is the config's
	funcs := template.FuncMap{
		"env": func(name string) (string, error) {
			for _, c := range world.Credentials {
				if c.Name == name {
					return "x", nil
				}
			}
			return "", fmt.Errorf("no credential %q in the case's world", name)
		},
		"runid":    func() string { return "x" },
		"run_date": func() string { return sax.FakeRunDate },
		"keyless":  func() bool { return keyless },
		"inbox": func(name string) (string, error) {
			if slices.Contains(world.Inboxes, name) {
				return "x", nil
			}
			return "", fmt.Errorf("no inbox %q in the case's world", name)
		},
		"service": func(name string) (string, error) {
			for _, sv := range world.Services {
				if sv.Name == name {
					return "x", nil
				}
			}
			return "", fmt.Errorf("no service %q in the case's world", name)
		},
		"browser": func() (string, error) {
			if !world.Browser {
				return "", errors.New("the case's world has no browser")
			}
			return "x", nil
		},
	}
	t, err := template.New("follow-up").Funcs(funcs).Option("missingkey=error").Parse(text)
	if err != nil {
		l.bad(n.path, "the text's template doesn't parse: %s", templateErr(err))
		return
	}
	if len(t.Templates()) > 1 {
		l.bad(n.path, "the text's template defines a template: a follow-up's templates are {{env \"name\"}}, {{runid}}, {{run_date}}, {{inbox \"name\"}}, {{service \"name\"}}, {{browser}}, {{keyless}} and {{.k}}")
		return
	}
	if why := walkFollowUp(t.Tree.Root, vars); why != "" {
		l.bad(n.path, "%s", why)
		return
	}
	stood := map[string]any{}
	for k := range vars {
		stood[k] = "x"
	}
	for _, keyless = range []bool{false, true} {
		if err := t.Execute(io.Discard, stood); err != nil {
			l.bad(n.path, "the text's template can't render: %s", templateErr(err))
			return
		}
	}
}

// walkFollowUp checks every branch of a follow-up's template: {{.k}} names a start var (one
// level: a start var is text), and there is no range or named template.
func walkFollowUp(nd tparse.Node, vars map[string]bool) string {
	field := func(ident []string) string {
		if len(ident) == 0 {
			return ""
		}
		if !vars[ident[0]] {
			return fmt.Sprintf("{{.%s}} names no start var: drive.start.vars gives a follow-up's {{.k}}", ident[0])
		}
		if len(ident) > 1 {
			return fmt.Sprintf("{{.%s}}: a start var is text, with no fields", strings.Join(ident, "."))
		}
		return ""
	}
	switch x := nd.(type) {
	case *tparse.ListNode:
		if x == nil {
			return ""
		}
		for _, c := range x.Nodes {
			if why := walkFollowUp(c, vars); why != "" {
				return why
			}
		}
	case *tparse.ActionNode:
		return walkFollowUp(x.Pipe, vars)
	case *tparse.PipeNode:
		if x == nil {
			return ""
		}
		for _, c := range x.Cmds {
			if why := walkFollowUp(c, vars); why != "" {
				return why
			}
		}
	case *tparse.CommandNode:
		for _, a := range x.Args {
			if why := walkFollowUp(a, vars); why != "" {
				return why
			}
		}
	case *tparse.FieldNode:
		return field(x.Ident)
	case *tparse.VariableNode:
		if len(x.Ident) > 1 && x.Ident[0] == "$" {
			return field(x.Ident[1:])
		}
	case *tparse.ChainNode:
		return walkFollowUp(x.Node, vars)
	case *tparse.IfNode:
		return walkBranch(&x.BranchNode, vars)
	case *tparse.WithNode:
		return walkBranch(&x.BranchNode, vars)
	case *tparse.RangeNode:
		return "a follow-up's template has no range: its values are text"
	case *tparse.TemplateNode:
		return "a follow-up's template calls no named template"
	}
	return ""
}

func walkBranch(b *tparse.BranchNode, vars map[string]bool) string {
	for _, c := range []tparse.Node{b.Pipe, b.List, b.ElseList} {
		if c == nil {
			continue
		}
		if l, ok := c.(*tparse.ListNode); ok && l == nil {
			continue
		}
		if why := walkFollowUp(c, vars); why != "" {
			return why
		}
	}
	return ""
}

// templateErr is a template error without text/template's "template: follow-up:1:5: " prefix
// where it has one.
func templateErr(err error) string {
	var e template.ExecError
	if errors.As(err, &e) {
		err = e.Err
	}
	s := err.Error()
	if i := strings.Index(s, ": "); strings.HasPrefix(s, "template: ") && i >= 0 {
		rest := s[i+2:]
		if j := strings.Index(rest, ": "); j >= 0 && strings.HasPrefix(rest, "follow-up:") {
			return rest[j+2:]
		}
	}
	return s
}
