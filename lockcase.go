// The case's half of sax.lock (internal/saxlock holds the file): a case's hash, whether an
// accepted run still stands for it, sax accept's callbacks, and a run's options filled from the
// lock.

package sax

import (
	"encoding/json"

	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
)

// caseHash hashes a case as sax collects it (saxlock.CaseHash): the manifest's view of it (fields,
// assertions, Drive's turns on empty replies, Grade's commands; no file positions), its source
// when src is the suite's, and the files of its Repo, Grading, SetupFiles and skill directories,
// and its Sources. basis says which of these it covers.
func caseHash(s *Suite, c Case, suiteDir string, src *srcscan.Pkg) (hash, basis string, err error) {
	m := buildCaseManifest(s, c, suiteDir, src, nil, nil)
	m.StripLocations()
	b, err := json.Marshal(m)
	if err != nil {
		return "", "", err
	}
	dirs := []string{c.World.Repo, c.Grading, c.World.SetupFiles}
	for _, sk := range c.World.Skills {
		dirs = append(dirs, sk.Dir)
	}
	return saxlock.CaseHash(saxlock.HashInput{Manifest: b, CaseID: c.ID, Src: src, SuiteDir: suiteDir, Dirs: dirs, Sources: c.Sources})
}

// acceptanceState is "" when an accepted run still stands for its case, else why not.
func acceptanceState(s *Suite, c Case, suiteDir string, src *srcscan.Pkg, a saxlock.Accepted) string {
	h, basis, err := caseHash(s, c, suiteDir, src)
	return saxlock.AcceptanceState(a, h, basis, err)
}

// lockFindings are validate's findings about sax.lock (saxlock.Findings), with each accepted run
// checked against the suite's case.
func lockFindings(s *Suite, suiteDir, backend string, src *srcscan.Pkg) (findings, warnings []string) {
	return saxlock.Findings(suiteDir, backend, func(a saxlock.Accepted) (bool, string) {
		c, err := s.caseByID(a.Case)
		if err != nil {
			return false, ""
		}
		return true, acceptanceState(s, *c, suiteDir, src, a)
	})
}
