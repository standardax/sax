package measure

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// RunSelection runs each case sel chooses once (RunChosen); false, said on w when nothing ran,
// for RunChosen's errors.
func RunSelection(ctx context.Context, w io.Writer, s Suite, sel Selection, runDir, harness, group string, run RunFunc) bool {
	ch, err := s.Choose(sel)
	if err == nil {
		err = RunChosen(ctx, w, s, ch, runDir, harness, group, run)
	}
	var rf *RunFailed
	if err != nil && !errors.As(err, &rf) {
		fmt.Fprintln(w, "sax:", err)
	}
	return err == nil
}
