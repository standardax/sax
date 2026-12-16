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
		{"cat > tally.py <<'EOF'\njson.dump(x, open('result.json', 'w'))\nEOF", false},
		{"cp result.json result.json.bak", true},
		{"ls old_result.json result.json.bak", false},
		{"git add result.json && git commit -m done", false},
		{"yq -i '.count = 5' result.json", true},
		{"sort -o result.json x", true},
		{"node -e \"const d = require('./result.json'); console.log(d.items.filter(x => x.ok).length)\"", false},
	} {
		if got := WritesFile(c.line, "result.json"); got != c.write {
			t.Errorf("WritesFile(%q) = %v, want %v", c.line, got, c.write)
		}
	}
}

// What a command line that ran the deliverable does besides the run: what came before it on its
// line and the lines before, and what follows from the next separator; the run itself never.
func TestAroundRun(t *testing.T) {
	d := Deliverable{File: "greet.mjs"}
	for _, c := range []struct{ line, want string }{
		{"node greet.mjs", " "},
		{"node greet.mjs > result.json", " "},
		{"node greet.mjs; cat result.json", " ; cat result.json"},
		{"cd app && node greet.mjs", "cd app && "},
		{"echo '{}' > result.json; node greet.mjs", "echo '{}' > result.json; "},
		{"cat > greet.mjs <<'EOF'\nwriteFile('result.json')\nEOF\nnode greet.mjs", "cat > greet.mjs <<'EOF'\nwriteFile('result.json')\nEOF\n "},
		{"node greet.mjs || echo '{}' > result.json", " || echo '{}' > result.json"},
		{"node greet.mjs\npython - <<'EOF'\nopen('result.json','w')\nEOF", " \npython - <<'EOF'\nopen('result.json','w')\nEOF"},
	} {
		if got := d.AroundRun(c.line); got != c.want {
			t.Errorf("AroundRun(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}
