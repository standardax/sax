package manifest

// What the root uses to build a case's model, in plain text: where its code is, its grading
// commands, and what the manifest can't show.

import (
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
)

// AddCantShow adds to m.CantShow what the manifest can't show of the case, from its model (its
// assertions, grading commands, Drive's branches and Where): custom code, what each grading
// command checks, Grade when it ran no command (gradeRanNone), Drive's other branches when the
// case has a Drive (hasDrive; srcLoaded: the suite's source was read), and Reset and Cleanup.
func (m *Case) AddCantShow(gradeRanNone, hasDrive, srcLoaded bool) {
	for _, a := range m.Assertions {
		if a.Custom {
			at := ""
			if a.Where != "" {
				at = ", asserted at " + a.Where
			}
			m.CantShow = append(m.CantShow, "custom code: "+a.Text+at)
		}
	}
	for _, g := range m.Grade {
		reported := "the checks it reports"
		if len(g.Checks) > 0 {
			reported = "the checks it reported (" + strings.Join(g.Checks, ", ") + ")"
		}
		m.CantShow = append(m.CantShow, fmt.Sprintf("grading command %q: what it checks beyond %s; its source is %s", g.Name, reported, g.Script))
	}
	if gradeRanNone {
		m.CantShow = append(m.CantShow, "Grade's commands: it ran none when Drive's replies were empty; its code is at "+OrUnknown(m.Where["Grade"]))
	}
	switch {
	case !hasDrive:
	case !srcLoaded:
		m.CantShow = append(m.CantShow, "Drive's other branches: the suite's source wasn't read, so turns Drive takes on other replies aren't shown; its code is at "+OrUnknown(m.Where["Drive"]))
	case !m.SourceRead:
		m.CantShow = append(m.CantShow, "Drive's other branches: the case's literal wasn't found in the suite's source, so turns Drive takes on other replies aren't shown; its code is at "+OrUnknown(m.Where["Drive"]))
	case len(m.DriveBranches) > 0:
		m.CantShow = append(m.CantShow, "Drive's other branches: it branches at "+strings.Join(m.DriveBranches, ", ")+"; turns it takes on other replies aren't shown")
	}
	for _, name := range []string{"Reset", "Cleanup"} {
		if at := m.Where[name]; at != "" {
			m.CantShow = append(m.CantShow, fmt.Sprintf("what %s does (code run on the host, outside the sandbox): %s", name, at))
		}
	}
}

// OrUnknown is s, or "an unknown place" for none.
func OrUnknown(s string) string {
	if s == "" {
		return "an unknown place"
	}
	return s
}

// FuncWhere is where a function (a literal or a named one) is defined, relative to the suite.
func FuncWhere(f any, suiteDir string) string {
	v := reflect.ValueOf(f)
	if !v.IsValid() || v.Kind() != reflect.Func || v.IsNil() {
		return ""
	}
	fn := runtime.FuncForPC(v.Pointer())
	if fn == nil {
		return ""
	}
	file, line := fn.FileLine(fn.Entry())
	return RelWhere(file, line, suiteDir)
}

// RelWhere is file:line, with file relative to the suite's directory when it's under it.
func RelWhere(file string, line int, suiteDir string) string {
	if file == "" {
		return ""
	}
	if f, ptr, ok := strings.Cut(file, "#"); ok && line == 0 {
		// A config suite's place: the file made relative, its JSON Pointer kept as it is.
		return strings.TrimSuffix(RelWhere(f, 1, suiteDir), ":1") + "#" + ptr
	}
	if abs, err := filepath.Abs(suiteDir); err == nil {
		if rel, err := filepath.Rel(abs, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
	}
	if line == 0 {
		return filepath.ToSlash(file) // a config suite's location: vendor.json#/cases/0/checks/3
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(file), line)
}

// CommandText shows a command: argv joined, with an inline script (bash -c) by its size.
func CommandText(cmd []string) string {
	for i, a := range cmd {
		if (a == "-c" || a == "-lc") && i+1 < len(cmd) && strings.Contains(cmd[i+1], "\n") {
			lines := strings.Count(strings.TrimSpace(cmd[i+1]), "\n") + 1
			return strings.Join(cmd[:i+1], " ") + fmt.Sprintf(" <an inline script of %d lines>", lines) + tailArgs(cmd[i+2:])
		}
	}
	return strings.Join(cmd, " ")
}

func tailArgs(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return " " + strings.Join(a, " ")
}

// GradeScript is where a grading command's source is: a file under the case's Grading folder
// (grading, as the suite names it; the command names it /grading/...), else inline in Grade (at
// gradeAt).
func GradeScript(cmd []string, grading, gradeAt string) string {
	for _, a := range cmd {
		if strings.HasPrefix(a, "/grading/") && grading != "" {
			return filepath.ToSlash(filepath.Join(grading, strings.TrimPrefix(a, "/grading/")))
		}
		if strings.HasPrefix(a, "/reference-lib/") {
			return "the suite's ReferenceLib: " + strings.TrimPrefix(a, "/reference-lib/")
		}
	}
	return "inline in Grade, at " + OrUnknown(gradeAt)
}
