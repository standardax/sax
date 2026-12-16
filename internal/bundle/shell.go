package bundle

import (
	"regexp"
	"strings"
)

// shellCommand is one simple command of a shell script: its words with quotes removed, without
// its redirections and their targets.
type shellCommand struct {
	words []string
}

// heredocOp finds a here-document's operator and delimiter on a line, quoted or not, escaped or not
// (<<EOF, <<'EOF', <<"EOF", <<-EOF, << \EOF, <<\"EOF\" inside a double-quoted bash -c script), but
// never a here-string (<<<).
var heredocOp = regexp.MustCompile(`(^|[^<])<<(-?)[ \t]*\\?["']?\\?([A-Za-z_][A-Za-z0-9_.-]*)\\?["']?`)

// dropHeredocs removes each here-document's body and closing line from a command line, read as
// raw text with no quotes tracked, and its operator from the line that opens it. It's the fallback
// for a line whose recording redacted a secret (redactedMarker): the redaction can eat a backslash
// before a quote in a body inside bash -lc "...", so the line's quotes no longer balance and
// splitShell can't find the body. A here-document is dropped only when its closing line is there:
// the delimiter alone on a line (after tabs, for <<-), or followed by the one quote that closes the
// wrapper (PY" ending bash -lc "..."), which is kept.
func dropHeredocs(script string) string {
	if !strings.Contains(script, "<<") {
		return script
	}
	lines := strings.Split(script, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		ms := heredocOp.FindAllStringSubmatchIndex(line, -1)
		if len(ms) == 0 {
			out = append(out, line)
			continue
		}
		// Each operator's body follows the line, in order: find every closing line first.
		j, closes, tails := i+1, make([]int, 0, len(ms)), make([]string, 0, len(ms))
		for _, m := range ms {
			dash, word := line[m[4]:m[5]] == "-", line[m[6]:m[7]]
			k, tail := closingLine(lines, j, word, dash)
			if k < 0 {
				break
			}
			closes, tails, j = append(closes, k), append(tails, tail), k+1
		}
		if len(closes) < len(ms) {
			out = append(out, line) // a body runs to the end: splitShell skips it so
			continue
		}
		var b strings.Builder
		at := 0
		for _, m := range ms {
			b.WriteString(line[at:m[3]]) // up to the operator, keeping the character before it
			at = m[1]
		}
		b.WriteString(line[at:])
		b.WriteString(strings.Join(tails, ""))
		out = append(out, b.String())
		i = closes[len(closes)-1]
	}
	return strings.Join(out, "\n")
}

// closingLine is the index of the line from start that closes a here-document delimited by word,
// and the wrapper's closing quote after the word on it, if any; -1 if no line closes it.
func closingLine(lines []string, start int, word string, dash bool) (int, string) {
	for k := start; k < len(lines); k++ {
		l := strings.TrimSuffix(lines[k], "\r")
		if dash {
			l = strings.TrimLeft(l, "\t")
		}
		if rest, ok := strings.CutPrefix(l, word); ok && (rest == "" || rest == `"` || rest == "'") {
			return k, rest
		}
	}
	return -1, ""
}

// splitShell splits a shell script into its simple commands, as far as reading their words needs:
// on ;, &, &&, ||, |, |&, line breaks, and the parentheses and braces of subshells and groups,
// outside quotes. Quotes and backslashes are removed as the shell removes them ('...', "...",
// $'...', \x); $(...), `...`, <(...) and arrays stay inside their word, unsplit; a comment runs to
// the end of its line. Redirections (>, >>, 2>&1, <, &>, <<<) are dropped with their targets. A
// here-document's body (<<EOF, <<'EOF', <<-EOF) is skipped up to the line that is its delimiter
// alone (after tabs, for <<-), or to the end of the script when no line is. A quote left open
// runs to the end of the script, inside its word.
func splitShell(script string) []shellCommand {
	rs := []rune(script)
	var cmds []shellCommand
	var words []string
	var cur strings.Builder
	type heredoc struct {
		word string
		dash bool
	}
	var pending []heredoc // here-documents opened on this line: their bodies follow it
	const (
		none = iota
		redirect
		delimiter
		delimiterDash
	)
	inWord, target := false, none // target: what the next word is, when not a command's
	endWord := func() {
		if !inWord {
			return
		}
		switch target {
		case redirect:
		case delimiter, delimiterDash:
			pending = append(pending, heredoc{cur.String(), target == delimiterDash})
		default:
			words = append(words, cur.String())
		}
		target = none
		cur.Reset()
		inWord = false
	}
	endCommand := func() {
		endWord()
		target = none // a redirection with no target never takes the next command's program
		if len(words) > 0 {
			cmds = append(cmds, shellCommand{words: words})
		}
		words = nil
	}
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\'':
			inWord = true
			i = copyUntil(rs, i+1, '\'', &cur)
		case c == '"':
			inWord = true
			i = copyDouble(rs, i+1, &cur)
		case c == '$' && i+1 < len(rs) && rs[i+1] == '\'':
			inWord = true
			i = copyANSI(rs, i+2, &cur)
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			inWord = true
			cur.WriteRune('$')
			i = copyBalanced(rs, i+1, &cur)
		case c == '`':
			inWord = true
			cur.WriteRune('`')
			i = copyUntil(rs, i+1, '`', &cur)
			cur.WriteRune('`')
		case c == '\\':
			if i+1 < len(rs) {
				i++
				if rs[i] != '\n' { // a backslash before a line break joins the lines
					inWord = true
					cur.WriteRune(rs[i])
				}
			}
		case c == '#' && !inWord:
			for i+1 < len(rs) && rs[i+1] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '(' && inWord && strings.HasSuffix(cur.String(), "="):
			i = copyBalanced(rs, i, &cur) // an array: a=(x y)
		case (c == '<' || c == '>') && i+1 < len(rs) && rs[i+1] == '(':
			endWord()
			inWord = true
			cur.WriteRune(c)
			i = copyBalanced(rs, i+1, &cur) // <(cmd): a file name, a word of its own
		case c == '<' || c == '>' || c == '&' && i+1 < len(rs) && rs[i+1] == '>':
			if inWord && isDigits(cur.String()) {
				cur.Reset() // 2>: the descriptor, not a word
				inWord = false
			}
			endWord()
			op := readRedirection(rs, i)
			i += len(op) - 1
			switch op {
			case "<<":
				target = delimiter
			case "<<-":
				target = delimiterDash
			default:
				target = redirect
			}
		case c == '\n':
			endCommand()
			for _, h := range pending {
				if i = skipBody(rs, i+1, h.word, h.dash); i >= len(rs) {
					return cmds // no closing line: the body is the rest of the script
				}
			}
			pending = nil
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			endCommand()
			if i+1 < len(rs) && (c == '&' && rs[i+1] == '&' || c == '|' && (rs[i+1] == '|' || rs[i+1] == '&') || c == ';' && rs[i+1] == ';') {
				i++
			}
		case (c == '{' || c == '}') && !inWord && len(words) == 0 && (i+1 == len(rs) || strings.ContainsRune(" \t\n;", rs[i+1])):
			endCommand() // a group's brace, a word of its own at a command's start
		default:
			inWord = true
			cur.WriteRune(c)
		}
	}
	endCommand()
	return cmds
}

// skipBody skips a here-document's body starting at rs[start], the line after its operator's:
// it returns the index of the line break ending its closing line (the delimiter alone, after
// tabs for <<-), or len(rs) when no line closes it.
func skipBody(rs []rune, start int, word string, dash bool) int {
	for at := start; at < len(rs); {
		end := at
		for end < len(rs) && rs[end] != '\n' {
			end++
		}
		l := strings.TrimSuffix(string(rs[at:end]), "\r")
		if dash {
			l = strings.TrimLeft(l, "\t")
		}
		if l == word {
			return end
		}
		at = end + 1
	}
	return len(rs)
}

// readRedirection is the redirection operator at rs[i]: <, <<, <<-, <<<, <>, <&, >, >>, >|, >&,
// &>, &>>.
func readRedirection(rs []rune, i int) string {
	for _, op := range []string{"&>>", "&>", "<<<", "<<-", "<<", "<>", "<&", ">>", ">|", ">&", "<", ">"} {
		if strings.HasPrefix(string(rs[i:min(len(rs), i+len(op))]), op) {
			return op
		}
	}
	return string(rs[i])
}

// copyUntil copies rs from i up to the closing rune end, returning end's index (the last index
// when it never comes).
func copyUntil(rs []rune, i int, end rune, b *strings.Builder) int {
	for ; i < len(rs); i++ {
		if rs[i] == end {
			return i
		}
		b.WriteRune(rs[i])
	}
	return len(rs) - 1
}

// copyDouble copies a double-quoted string's content from i, where a backslash escapes only $, `,
// ", \ and a line break (which it removes), returning the closing quote's index. $(...) and `...`
// inside it are copied whole, their own quotes included.
func copyDouble(rs []rune, i int, b *strings.Builder) int {
	for ; i < len(rs); i++ {
		switch c := rs[i]; {
		case c == '"':
			return i
		case c == '\\' && i+1 < len(rs) && strings.ContainsRune("$`\"\\\n", rs[i+1]):
			i++
			if rs[i] != '\n' {
				b.WriteRune(rs[i])
			}
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			b.WriteRune('$')
			i = copyBalanced(rs, i+1, b)
		case c == '`':
			b.WriteRune('`')
			i = copyUntil(rs, i+1, '`', b)
			b.WriteRune('`')
		default:
			b.WriteRune(c)
		}
	}
	return len(rs) - 1
}

// copyANSI copies a $'...' string's content from i, decoding \n, \t, \\, \' and \", returning the
// closing quote's index.
func copyANSI(rs []rune, i int, b *strings.Builder) int {
	for ; i < len(rs); i++ {
		switch c := rs[i]; {
		case c == '\'':
			return i
		case c == '\\' && i+1 < len(rs):
			i++
			switch rs[i] {
			case 'n':
				b.WriteRune('\n')
			case 't':
				b.WriteRune('\t')
			case '\\', '\'', '"':
				b.WriteRune(rs[i])
			default:
				b.WriteRune('\\')
				b.WriteRune(rs[i])
			}
		default:
			b.WriteRune(c)
		}
	}
	return len(rs) - 1
}

// copyBalanced copies the parenthesized text opening at rs[i] up to its matching parenthesis,
// both included, skipping parentheses inside quotes, and returns the closing one's index (the last
// index when it never closes).
func copyBalanced(rs []rune, i int, b *strings.Builder) int {
	depth := 0
	var quote rune
	ansi := false // the quote is $'...', where a backslash escapes
	for ; i < len(rs); i++ {
		c := rs[i]
		b.WriteRune(c)
		switch {
		case quote != 0:
			if c == '\\' && (quote == '"' || ansi) && i+1 < len(rs) {
				i++
				b.WriteRune(rs[i])
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote, ansi = c, c == '\'' && i > 0 && rs[i-1] == '$'
		case c == '\\' && i+1 < len(rs):
			i++
			b.WriteRune(rs[i])
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(rs) - 1
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
