package configv2

import (
	"fmt"
	"os"
)

// pickStudy is the config's pick study: pick:, or preference:, the key's earlier name, read as the
// same. A config with both is refused (V-PICK-TWICE, by the expander); pick: is the one read.
func pickStudy(root *Node) *Node {
	if n := root.Get("pick"); n != nil {
		return n
	}
	return root.Get("preference")
}

// resolvePreference checks pick.repo, the pick study's starter folder, as resolve checks a
// case's repo: a folder inside the config's, reached only through plain folders (V-PATH),
// through an os.Root on the config's folder. A folder not there yet is no finding here.
func resolvePreference(src *Source) Diagnostics {
	var d diags
	n := pickStudy(src.Root).Get("repo")
	if n == nil {
		return nil
	}
	rel, ok := n.Text()
	if !ok {
		return nil // V-TYPE says so
	}
	clean, why := folderPath(rel)
	if why != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("%s %q: %s", n.Path(), rel, why), "name a folder inside the config's folder, such as starter/")
		return d.result()
	}
	root, err := os.OpenRoot(src.Dir)
	if err != nil {
		d.errAt(n, "V-READ", "the config's folder: "+err.Error(), "")
		return d.result()
	}
	defer root.Close()
	if link := symlinkOn(root, clean); link != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("%s %q: %s is a symbolic link; the starter folder is read only through plain folders", n.Path(), rel, link),
			"make "+link+" a plain folder inside the config's folder")
		return d.result()
	}
	if why := checkFolder(root, clean); why != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("%s %q %s", n.Path(), rel, why), "name a plain folder inside the config's folder")
	}
	return d.result()
}
