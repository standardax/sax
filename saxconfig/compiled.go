package saxconfig

// A check, an assertion, a value or a matcher the author wrote never compiles to nothing in
// silence: each compile below that returns nothing for a node that's there without a problem
// reported (faulted) reports one, so a malformed check fails the load instead of being dropped
// ungraded.

func (l *loader) statement(n *node) stmtB {
	before := l.faulted()
	s := l.statementOf(n)
	l.compiledTo(n, s == nil, before, "check")
	return s
}

func (l *loader) assertion(n *node, c ctx) assertB {
	before := l.faulted()
	a := l.assertionOf(n, c)
	l.compiledTo(n, a == nil, before, "assertion")
	return a
}

func (l *loader) value(n *node, c ctx) valB {
	before := l.faulted()
	v := l.valueOf(n, c)
	l.compiledTo(n, v == nil, before, "value")
	return v
}

func (l *loader) matcher(n *node, c ctx) matchB {
	before := l.faulted()
	m := l.matcherOf(n, c)
	l.compiledTo(n, m == nil, before, "matcher")
	return m
}

// compiledTo reports n, a what that compiled to nothing (none) with no problem since before.
func (l *loader) compiledTo(n *node, none bool, before int, what string) {
	if none && n != nil && l.faulted() == before {
		l.bad(n.path, "this %s compiles to nothing sax can check: it would be dropped ungraded; check its keys and values", what)
	}
}
