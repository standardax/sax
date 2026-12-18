package configv2

import (
	"fmt"
	"os"
)

// resolvePreference checks preference.repo, the pick study's starter folder, as resolve checks a
// case's repo: a folder inside the config's, reached only through plain folders (V-PATH),
// through an os.Root on the config's folder. A folder not there yet is no finding here.
func resolvePreference(src *Source) Diagnostics {
	var d diags
	n := src.Root.Get("preference").Get("repo")
	if n == nil {
		return nil
	}
	rel, ok := n.Text()
	if !ok {
		return nil // V-TYPE says so
	}
	clean, why := folderPath(rel)
	if why != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("preference.repo %q: %s", rel, why), "name a folder inside the config's folder, such as starter/")
		return d.result()
	}
	root, err := os.OpenRoot(src.Dir)
	if err != nil {
		d.errAt(n, "V-READ", "the config's folder: "+err.Error(), "")
		return d.result()
	}
	defer root.Close()
	if link := symlinkOn(root, clean); link != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("preference.repo %q: %s is a symbolic link; the starter folder is read only through plain folders", rel, link),
			"make "+link+" a plain folder inside the config's folder")
		return d.result()
	}
	if _, why := listFolder(root, clean); why != "" {
		d.errAt(n, "V-PATH", fmt.Sprintf("preference.repo %q %s", rel, why), "name a plain folder inside the config's folder")
	}
	return d.result()
}
