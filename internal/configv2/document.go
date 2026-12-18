package configv2

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Document is what the v1 loaders read for the config at path, with b its bytes: b itself for a
// v1 config (without its "version": 1), or a v2 config's expansion. exp is nil for v1. A v2
// config that doesn't expand returns its Diagnostics as the error; warnings come back beside a
// document.
func Document(path string, b []byte) (doc []byte, exp *Expansion, warnings Diagnostics, err error) {
	v, v1, err := DetectVersion(path, b)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if v < 2 {
		return v1, nil, nil, nil
	}
	exp, ds := Load(path)
	if exp == nil {
		return nil, nil, nil, ds
	}
	return exp.Document, exp, ds, nil
}

// ReadDocument is Document for the file at path.
func ReadDocument(path string) ([]byte, *Expansion, Diagnostics, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	return Document(path, b)
}

// Where names the v2 place a JSON Pointer into the expansion came from: the nearest pointer at
// or above it that the v2 config wrote, as "file:line:col". It's "" when nothing maps.
func (x *Expansion) Where(ptr string) string {
	if x == nil {
		return ""
	}
	for p := ptr; ; {
		if pos, ok := x.SourceMap[p]; ok {
			return pos.String()
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			return ""
		}
		p = p[:i]
	}
}

// Origin is what generated the statement at a JSON Pointer, if the expander did.
func (x *Expansion) Origin(ptr string) string {
	if x == nil {
		return ""
	}
	for p := ptr; ; {
		if o, ok := x.Origins[p]; ok {
			return o
		}
		i := strings.LastIndexByte(p, '/')
		if i < 0 {
			return ""
		}
		p = p[:i]
	}
}

// Pointers are the source map's pointers, sorted.
func (x *Expansion) Pointers() []string {
	ps := make([]string, 0, len(x.SourceMap))
	for p := range x.SourceMap {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	return ps
}
