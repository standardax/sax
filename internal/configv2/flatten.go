package configv2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A flattened config's first line: flatPrefix, the root file's name, and flatMark.
const (
	flatPrefix = "# One file of "
	flatMark   = "from sax-check config flatten"
)

// flatHeaderRE is a flattened config's whole first line, as Flatten writes it.
var flatHeaderRE = regexp.MustCompile(`^` + regexp.QuoteMeta(flatPrefix) + `[^\n]+ and its includes, ` + regexp.QuoteMeta(flatMark) + `: edit those, not this\.$`)

// IsFlat reports whether b's first line is the header Flatten writes, exactly. The header alone
// is a claim anyone can copy: what a flattened file may do beyond an ordinary one (be larger, be
// written over by flatten) also needs its map (FlatPair).
func IsFlat(b []byte) bool {
	first, _, _ := bytes.Cut(b, []byte("\n"))
	return flatHeaderRE.Match(first)
}

// FlatMapName is the name of the map config flatten writes beside the flattened file name
// (sax.flat.yaml: sax.flat.map.json).
func FlatMapName(name string) string { return strings.TrimSuffix(name, ".yaml") + ".map.json" }

// FlatFileDigest is what a flattened file's map records of the file: "sha256:" and the hex
// SHA-256 of its bytes.
func FlatFileDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// FlatMap is the map config flatten writes beside a flattened file: the file's name, the
// expansion's digest, the file's own digest (FlatFileDigest), and where each of its lines came
// from.
type FlatMap struct {
	File       string         `json:"file"`
	Digest     string         `json:"digest"`
	FileSHA256 string         `json:"file_sha256"`
	Lines      map[int]string `json:"lines"`
}

// FlatPair reports whether flat, the file named name, and mapDoc, its map, are a pair flatten
// wrote and nobody changed since: flat starts with the header (IsFlat), and the map names the
// file and records flat's exact digest, the expansion's digest and the lines.
func FlatPair(name string, flat, mapDoc []byte) bool {
	var m FlatMap
	return IsFlat(flat) && json.Unmarshal(mapDoc, &m) == nil && m.File == name && m.Digest != "" &&
		m.Lines != nil && m.FileSHA256 == FlatFileDigest(flat)
}

// LoadFlat loads b, a flattened config named name, as though it were the root file in dir (the
// config's own folder, whose repos and setup files it names): resolve and the folders' digests
// read the real folder, so it expands, and digests, as the config does or not at all.
func LoadFlat(dir, name string, b []byte) (*Expansion, Diagnostics) {
	d := &diags{}
	if len(b) > MaxTotalBytes {
		d.errPos(Pos{File: name}, "", "V-LIMIT", fmt.Sprintf("the flattened config is over %d KiB", MaxTotalBytes>>10), "split the suite into two configs")
		return nil, d.result()
	}
	src := readFrom(dir, name, b, nil, d)
	if src == nil {
		return nil, d.result()
	}
	return loadSource(src, d)
}

// Flatten writes a read config as one v2 YAML file, its includes merged (§2.2), and for each of
// its lines (from 1) where the value on it was written: "file:line:col". Every scalar keeps how
// it was written (plain or quoted), so the file reads as the config did; the caller checks the
// two expand alike (sax-check config flatten does) before using it.
func Flatten(src *Source) ([]byte, map[int]string) {
	var b strings.Builder
	lines := map[int]string{}
	line := 1
	emit := func(s string, at Pos) {
		if _, ok := lines[line]; !ok {
			lines[line] = at.String()
		}
		b.WriteString(s + "\n")
		line++
	}
	emit(flatPrefix+src.Files[0].Name+" and its includes, "+flatMark+": edit those, not this.", src.Root.Pos)
	var write func(n *Node, indent string)
	write = func(n *Node, indent string) {
		switch n.Kind {
		case Map:
			for _, k := range n.Keys {
				v := n.Fields[k]
				if inline, ok := inlineScalar(v); ok {
					emit(indent+quoteKey(k)+": "+inline, n.KeyPos[k])
					continue
				}
				emit(indent+quoteKey(k)+":", n.KeyPos[k])
				write(v, indent+"  ")
			}
		case List:
			for _, it := range n.Items {
				if inline, ok := inlineScalar(it); ok {
					emit(indent+"- "+inline, it.Pos)
					continue
				}
				emit(indent+"-", it.Pos)
				write(it, indent+"  ")
			}
		}
	}
	write(src.Root, "")
	return []byte(b.String()), lines
}

// inlineScalar is a value written on its key's line: a scalar as it was written, or an empty
// map or list.
func inlineScalar(n *Node) (string, bool) {
	switch {
	case n.Kind == Map && len(n.Keys) == 0:
		return "{}", true
	case n.Kind == List && len(n.Items) == 0:
		return "[]", true
	case n.Kind == Map || n.Kind == List:
		return "", false
	case n.Plain && safePlain(n.Raw):
		return n.Raw, true
	case n.Kind == String:
		return quoteJSON(n.Str), true
	case n.Kind == Number:
		return n.Str, true
	case n.Kind == Bool:
		return strconv.FormatBool(n.Bool), true
	}
	return "null", true
}

// safePlain reports whether text written plain in a block reads back as itself.
func safePlain(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\n\r\t") && strings.TrimSpace(s) == s &&
		!strings.Contains(s, ": ") && !strings.Contains(s, " #") && !strings.HasSuffix(s, ":") &&
		!strings.ContainsAny(s[:1], "!&*{}[],#|>'\"%@`") && s != "-" && s != "?" && s != ":" &&
		!strings.HasPrefix(s, "- ") && !strings.HasPrefix(s, "? ") && !strings.HasPrefix(s, ": ")
}

func quoteKey(k string) string { return quoteJSON(k) }

func quoteJSON(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimRight(b.String(), "\n")
}

// retype converts plain YAML scalars in text-typed fields to text, following the tables.
func retype(n *Node, t string) *Node {
	if n == nil {
		return n
	}
	c := *n
	switch {
	case t == "text" || t == "url":
		if s, ok := n.Text(); ok && n.Kind != String {
			c.Kind, c.Str = String, s
		}
	case t == "texts" || t == "argv":
		c.Items = retypeItems(n, "text")
	case t == "text|texts":
		if n.Kind == List {
			c.Items = retypeItems(n, "text")
		} else {
			return retype(n, "text")
		}
	case t == "argvs":
		c.Items = retypeItems(n, "argv")
	case strings.HasPrefix(t, "[]"):
		c.Items = retypeItems(n, t[2:])
	case strings.HasPrefix(t, "map:"):
		c.Fields = map[string]*Node{}
		for _, k := range n.Keys {
			c.Fields[k] = retype(n.Fields[k], t[4:])
		}
	case strings.HasPrefix(t, "@"):
		o, ok := objects[t[1:]]
		if !ok || n.Kind != Map {
			return &c
		}
		c.Fields = map[string]*Node{}
		for _, k := range n.Keys {
			ft := "free"
			if f, ok := o.field(k); ok {
				ft = f.Type
			}
			c.Fields[k] = retype(n.Fields[k], ft)
		}
	}
	return &c
}

func retypeItems(n *Node, t string) []*Node {
	if n.Kind != List {
		return n.Items
	}
	out := make([]*Node, len(n.Items))
	for i, it := range n.Items {
		out[i] = retype(it, t)
	}
	return out
}
