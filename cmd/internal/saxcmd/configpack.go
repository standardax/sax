package saxcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/configv2"
	"github.com/standardax/sax/saxasset"
)

// packedAsset is one line of assets.json: what a hosted save's envelope lists ({kind, name, sha256}), and the
// archive's file and sizes.
type packedAsset struct {
	Kind          saxasset.Kind `json:"kind"`
	Name          string        `json:"name"`
	SHA256        string        `json:"sha256"`
	File          string        `json:"file"`
	Bytes         int64         `json:"bytes"`
	ExpandedBytes int64         `json:"expanded_bytes"`
	Files         int           `json:"files"`
}

// assetKindOf is a configv2 asset's archive kind and name: repo/<name> and reference/<name> by their folder's name
// (what a hosted envelope binds), setup files and grading folders by their path. A repo_git or the pick study's
// starter folder isn't packed ("" kind).
func assetKindOf(a configv2.Asset) (saxasset.Kind, string) {
	switch a.Kind {
	case "repo":
		return saxasset.Repo, strings.TrimPrefix(a.Name, "repo/")
	case "reference":
		return saxasset.Reference, strings.TrimPrefix(a.Name, "reference/")
	case "grading":
		return saxasset.Grading, strings.TrimPrefix(a.Name, "grading/")
	case "setup_files":
		return saxasset.Setup, a.Name
	}
	return "", ""
}

// configPack is sax-check config pack: each starter repo and reference the config's cases name (with all, their setup
// and grading folders too, which only a local run reads), packed into dir as <kind>-<name>.tar.gz (saxasset's rules),
// and dir/assets.json listing them. Nothing is written unless every folder packs. The secret scan spares nothing:
// a hosted service scans an upload without the config's examples, so an asset holding a secret-shaped example is
// refused on both sides.
func configPack(path, dir string, all bool, format string, stdout, stderr io.Writer) int {
	exp, ds := configv2.Load(path)
	if exp == nil {
		printDiagnostics(ds, format, stdout)
		return 1
	}
	type packed struct {
		packedAsset
		data []byte
	}
	// The archives never go inside a folder they pack (it would change that folder's digest).
	if absOut, err := filepath.Abs(dir); err == nil {
		for _, a := range exp.Assets {
			if kind, _ := assetKindOf(a); kind == "" {
				continue
			}
			src := filepath.Join(exp.Source.Dir, filepath.FromSlash(a.Name))
			if rel, err := filepath.Rel(src, absOut); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				fmt.Fprintf(stderr, "config pack: -o %s is inside %s, a folder it packs\n", dir, a.Name)
				return 2
			}
		}
	}
	var packs []packed
	var problems []string
	for _, a := range exp.Assets {
		kind, name := assetKindOf(a)
		if kind == "" || !all && kind != saxasset.Repo && kind != saxasset.Reference {
			continue
		}
		if a.SHA256 == "absent" {
			problems = append(problems, fmt.Sprintf("%s: not there", a.Name))
			continue
		}
		root, err := os.OpenRoot(filepath.Join(exp.Source.Dir, filepath.FromSlash(a.Name)))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", a.Name, err))
			continue
		}
		ar, err := saxasset.Pack(root, kind, nil)
		root.Close()
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", a.Name, err))
			continue
		}
		file := string(kind) + "-" + name + ".tar.gz"
		if kind == saxasset.Setup || strings.Contains(name, "/") {
			// A setup folder's path may hold "/": its archive's name adds the path's hash, so no two share one.
			sum := sha256.Sum256([]byte(name))
			file = string(kind) + "-" + strings.ReplaceAll(name, "/", "-") + "-" + hex.EncodeToString(sum[:4]) + ".tar.gz"
		}
		packs = append(packs, packed{packedAsset{Kind: kind, Name: name, SHA256: ar.SHA256, File: file, Bytes: ar.Bytes,
			ExpandedBytes: ar.ExpandedBytes, Files: ar.Files}, ar.Data})
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(stderr, "config pack: "+p)
		}
		return 1
	}
	if err := writePacked(dir, packs, func(p packed) (string, []byte) { return p.File, p.data }, func() []byte {
		list := make([]packedAsset, len(packs))
		for i, p := range packs {
			list[i] = p.packedAsset
		}
		b, _ := json.MarshalIndent(map[string]any{"digest": exp.Digest, "assets": list}, "", "  ")
		return append(b, '\n')
	}()); err != nil {
		fmt.Fprintln(stderr, "config pack: "+err.Error())
		return 1
	}
	if format == "json" {
		list := make([]packedAsset, len(packs))
		for i, p := range packs {
			list[i] = p.packedAsset
		}
		printJSON(stdout, map[string]any{"dir": dir, "digest": exp.Digest, "assets": list})
		return 0
	}
	for _, p := range packs {
		fmt.Fprintf(stdout, "%s %s: %s (%d KiB, %d files) sha256 %s\n", p.Kind, p.Name, filepath.Join(dir, p.File), p.Bytes>>10, p.Files, p.SHA256)
	}
	fmt.Fprintf(stdout, "wrote %s: the assets a hosted save's envelope lists\n", filepath.Join(dir, "assets.json"))
	return 0
}

// writePacked writes each archive and assets.json into dir (made if missing; a folder of its own, never one of the
// config's), each to a new file renamed into place: a file there is replaced, never written through.
func writePacked[T any](dir string, items []T, file func(T) (string, []byte), index []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	put := func(name string, b []byte) error {
		if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file", filepath.Join(dir, name))
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return stageInto(root, name, b, 0o644)
	}
	for _, it := range items {
		name, b := file(it)
		if err := put(name, b); err != nil {
			return err
		}
	}
	return put("assets.json", index)
}
