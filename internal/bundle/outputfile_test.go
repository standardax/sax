package bundle

import "testing"

// An outcome's file is read at the root, else beside the program the agent made in a folder of its
// own, else at the one path ending in it; dependencies' folders are never looked in, and several
// candidates read none.
func TestResolveFile(t *testing.T) {
	d := Deliverable{File: "greet.mjs", OutputFile: "result.json"}
	for _, c := range []struct {
		name string
		fs   mapFS
		want string
	}{
		{"at the root", mapFS{"result.json": "{}", "app/result.json": "{}", "app/greet.mjs": ""}, "result.json"},
		{"beside the program", mapFS{"app/greet.mjs": "", "app/result.json": "{}", "other/result.json": "{}"}, "app/result.json"},
		{"one path ending in it", mapFS{"out/result.json": "{}"}, "out/result.json"},
		{"two candidates", mapFS{"a/result.json": "{}", "b/result.json": "{}"}, "result.json"},
		{"dependencies skipped", mapFS{"node_modules/x/result.json": "{}"}, "result.json"},
		{"too deep", mapFS{"a/b/c/d/e/f/g/result.json": "{}"}, "result.json"},
		{"cleaned", mapFS{"app/greet.mjs": "", "app/result.json": "{}"}, "app/result.json"},
	} {
		p := "result.json"
		if c.name == "cleaned" {
			p = "./result.json"
		}
		if got := ResolveFile(c.fs, p, d); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := ResolveFile(mapFS{"a/x.json": ""}, "../x.json", d); got != "../x.json" {
		t.Errorf("a path with .. is returned as it is: %q", got)
	}
}

// A command naming the output file writes it unless only a reading program names it: a redirection
// or a here-document body with a write marker writes, cat, jq, sed without -i and inline code
// without a write marker read; output-only redirections to elsewhere don't count.
func TestWritesFile(t *testing.T) {
	for _, c := range []struct {
		line  string
		write bool
	}{
		{"cat result.json", false},
		{"cat result.json 2>&1 | jq .count", false},
		{"jq . result.json 2>/dev/null", false},
		{"python3 -m json.tool result.json", false},
		{`python3 -c "import json; print(json.load(open('result.json')))"`, false},
		{`bash -lc "cat app/result.json"`, false},
		{"ls -la; git status", false},
		{"echo '{\"count\": 5}' > result.json", true},
		{"cat > result.json <<'EOF'\n{\"count\": 5}\nEOF", true},
		{"python - <<'EOF'\nimport json\njson.dump({'count': 5}, open('result.json', 'w'))\nEOF", true},
		{"python - <<'EOF'\nimport json\nprint(json.load(open('result.json')))\nEOF", false},
		{"node --input-type=module - <<'EOF'\nawait writeFile('result.json', '{}')\nEOF", true},
		{`python3 -c "import json; json.dump({}, open('result.json','w'))"`, true},
		{"sed -i 's/0/5/' result.json", true},
		{"cp tmp.json result.json", true},
		{"tee result.json < tmp.json", true},
		{"./fix.sh result.json", true},
	} {
		if got := WritesFile(c.line, "result.json"); got != c.write {
			t.Errorf("WritesFile(%q) = %v, want %v", c.line, got, c.write)
		}
	}
}

// What a command line does after it ran the deliverable: the rest of its line from the next
// separator, and the lines after; nothing when it ends with the run, and the source written
// before the run never counts.
func TestAfterRun(t *testing.T) {
	d := Deliverable{File: "greet.mjs"}
	for _, c := range []struct{ line, want string }{
		{"node greet.mjs", ""},
		{"node greet.mjs > result.json", ""},
		{"node greet.mjs; cat result.json", "; cat result.json"},
		{"cat > greet.mjs <<'EOF'\nwriteFile('result.json')\nEOF\nnode greet.mjs", ""},
		{"node greet.mjs || echo '{}' > result.json", "|| echo '{}' > result.json"},
		{"node greet.mjs\npython - <<'EOF'\nopen('result.json','w')\nEOF", "\npython - <<'EOF'\nopen('result.json','w')\nEOF"},
	} {
		if got := d.AfterRun(c.line); got != c.want {
			t.Errorf("AfterRun(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}
