// sax accept, pin's and a run's use of sax.lock: the command's half (internal/saxlock holds the
// file).

package cli

import (
	"fmt"
	"io"
	"time"

	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// Accept records a reviewed run as a case's accepted reference in sax.lock (saxlock.Accept): the
// case's hash now, the run judged again with the current Check (judgeRun, with jo; its
// verdict.json rewritten), and the suite's manifest now.
func Accept(w io.Writer, s *suite.Suite, caseID, runDir, suiteDir string, now time.Time, jo JudgeOptions) error {
	if suiteDir == "" {
		suiteDir = "."
	}
	if caseID != "" && s.Case(caseID) == nil {
		return fmt.Errorf("no case %q", caseID)
	}
	r, err := readRecordFile(runDir)
	if err != nil {
		return err
	}
	if caseID, err = caseOfRun(s, caseID, runDir, r); err != nil {
		return err
	}
	return saxlock.Accept(w, saxlock.AcceptInput{CaseID: caseID, RunDir: runDir, SuiteDir: suiteDir, Record: r, Now: now,
		Hash: func() (string, string, error) {
			src, _ := srcscan.Load(suiteDir)
			return s.Engine.CaseHash(suite.CaseRef{ID: caseID}, suiteDir, src)
		},
		JudgeAgain: func() (verdict.Run, error) {
			jo.SuiteDir = suiteDir
			v, _, err := JudgeRun(s, caseID, runDir, jo)
			return v, err
		},
		Manifest: func() (manifest.Manifest, error) {
			return s.Engine.Manifest(nil, suite.ManifestInput{SuiteDir: suiteDir})
		},
	})
}

// ApplyLock fills a run's image and model from the lock where the options leave them empty. The
// judge's model is ResolveJudge's: a lock's model counts only for the lock's own provider, so a
// suite judging with another provider never gets it.
func (o RunOptions) ApplyLock() RunOptions {
	l, err := saxlock.Read(o.SuiteDir)
	if err != nil || l == nil {
		return o
	}
	if h, ok := l.Harnesses[o.Harness]; ok {
		if o.Image == "" {
			o.Image = h.Image
		}
		if o.Model == "" {
			o.Model = h.Model
		}
	}
	return o
}

// LockNotes says how a finished run differs from sax.lock (saxlock.Notes); judge is nil when the
// run judged nothing.
func LockNotes(l *saxlock.File, r *rec.Record, judge *JudgeChoice, reference bool) []string {
	var in *saxlock.JudgeInUse
	if judge != nil {
		u := judge.InUse()
		in = &u
	}
	return saxlock.Notes(l, r, in, reference)
}

// InUse is the judge choice as sax.lock compares and pins it.
func (c JudgeChoice) InUse() saxlock.JudgeInUse {
	return saxlock.JudgeInUse{Provider: c.Provider, Model: c.Model, Fast: c.Fast, FastModel: c.FastModel, Threshold: c.Threshold, OnFail: c.OnFail}
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}
