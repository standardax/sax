package sax

// unifiedDiff renders one file's diff with three lines of context.
func unifiedDiff(path, before, after string, inStart, inEnd bool) string {
	return unifiedDiffOps(path, diffLines(splitLines(before), splitLines(after)), inStart, inEnd)
}

// rubricFiles is rubricFilesCut's section alone.
func rubricFiles(r *Record, rubric string) string {
	s, _ := rubricFilesCut(r, rubric)
	return s
}
