package refpatch

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const good = `diff --git a/src/app.js b/src/app.js
index 1111111..2222222 100644
--- a/src/app.js
+++ b/src/app.js
@@ -1 +1 @@
-old
+new
diff --git a/src/verify.js b/src/verify.js
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/src/verify.js
@@ -0,0 +1 @@
+module.exports = {}
diff --git a/old.txt b/new.txt
similarity index 100%
rename from old.txt
rename to new.txt
diff --git a/src/app.js b/src/copy.js
similarity index 100%
copy from src/app.js
copy to src/copy.js
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
index 4444444..0000000
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-x
`

func TestCheckAccepts(t *testing.T) {
	if why := Check([]byte(good)); why != "" {
		t.Fatal(why)
	}
}

func TestCheckRefuses(t *testing.T) {
	for name, c := range map[string]struct{ patch, want string }{
		"dotdot":     {strings.ReplaceAll(good, "src/app.js", "../app.js"), ".."},
		"git":        {strings.ReplaceAll(good, "src/app.js", ".git/hooks/pre-commit"), ".git"},
		"absolute":   {"diff --git a/x b/x\n--- /etc/passwd\n+++ b/x\n", "a/ or b/"},
		"symlink":    {"diff --git a/l b/l\nnew file mode 120000\n--- /dev/null\n+++ b/l\n@@ -0,0 +1 @@\n+/etc/passwd\n", "mode 120000"},
		"submodule":  {"diff --git a/m b/m\nnew file mode 160000\n--- /dev/null\n+++ b/m\n", "mode 160000"},
		"quoted":     {"diff --git \"a/\\056\\056/x\" \"b/\\056\\056/x\"\n", "quoted"},
		"empty mode": {"diff --git a/x b/x\nnew file mode \n", "plain file"},
		"nul":        {"diff --git a/x b/x\nGIT binary patch\n\x00\n", "NUL"},
		"index mode": {"diff --git a/l b/l\nindex 1111111..2222222 120000\n--- a/l\n+++ b/l\n", "mode 120000"},
		"plain diff": {"--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n", "outside a diff --git"},
		"rename out": {"diff --git a/a b/b\nrename from a\nrename to ../b\n", ".."},
		"empty":      {"", "no diff --git"},
		"not a diff": {"just text\n", "no diff --git"},
		"too large":  {strings.Repeat("x", MaxBytes+1), "over"},
		"backslash":  {strings.ReplaceAll(good, "src/app.js", `src\app.js`), "backslash"},
	} {
		t.Run(name, func(t *testing.T) {
			if why := Check([]byte(c.patch)); !strings.Contains(why, c.want) {
				t.Fatalf("Check = %q, want it to say %q", why, c.want)
			}
		})
	}
}

// A removed SQL comment ("-- old") and an added "++ i;" are hunk lines, never file headers; a binary hunk's data is
// taken as git writes it.
func TestCheckReadsHunksAsGitDoes(t *testing.T) {
	b, err := os.ReadFile("testdata/comments-and-binary.patch")
	if err != nil {
		t.Fatal(err)
	}
	if why := Check(b); why != "" {
		t.Fatal(why)
	}
	want := []File{{"bin.dat", "create"}, {"q.sql", "modify"}}
	if got := Files(b); !slices.Equal(got, want) {
		t.Fatalf("Files = %v, want %v", got, want)
	}
	for name, c := range map[string]struct{ patch, want string }{
		"rename old":    {"diff --git a/x b/y\nrename old ../z\nrename new w\n", "doesn't write between files"},
		"unknown":       {"diff --git a/x b/x\nmystery header\n--- a/x\n+++ b/x\n", "doesn't write between files"},
		"long hunk":     {"diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n-b\n+c\n", "longer than its header"},
		"short hunk":    {"diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n-a\n", "ends inside a hunk"},
		"nothing":       {"diff --git a/x b/x\n", "changes nothing"},
		"one empty":     {"diff --git a/x b/x\ndiff --git a/y b/y\n--- a/y\n+++ b/y\n@@ -1 +1 @@\n-a\n+b\n", "changes nothing"},
		"bad hunk head": {"diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ nonsense\n", "hunk header"},
	} {
		if why := Check([]byte(c.patch)); !strings.Contains(why, c.want) {
			t.Errorf("%s: Check = %q, want it to say %q", name, why, c.want)
		}
	}
}

func TestFiles(t *testing.T) {
	got := Files([]byte(good))
	want := []File{{"src/app.js", "modify"}, {"src/verify.js", "create"}, {"old.txt", "delete"}, {"new.txt", "create"}, {"src/copy.js", "create"}, {"gone.txt", "delete"}}
	if !slices.Equal(got, want) {
		t.Fatalf("Files = %v, want %v", got, want)
	}
}

// git writes "\ No newline at end of file" after the last line of a file that doesn't end with one, on either side;
// a patch made with git diff is accepted with it. The marker anywhere else is still not a header git writes.
func TestCheckNoNewlineMarker(t *testing.T) {
	for name, patch := range map[string]string{
		"new side":    "diff --git a/p.json b/p.json\nindex 1111111..2222222 100644\n--- a/p.json\n+++ b/p.json\n@@ -1,2 +1,2 @@\n {\n-  \"a\": 1\n+  \"a\": 2\n\\ No newline at end of file\n",
		"both sides":  "diff --git a/p.json b/p.json\nindex 1111111..2222222 100644\n--- a/p.json\n+++ b/p.json\n@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file\n",
		"then a file": "diff --git a/x b/x\nnew file mode 100644\n--- /dev/null\n+++ b/x\n@@ -0,0 +1 @@\n+x\n\\ No newline at end of file\ndiff --git a/y b/y\n--- a/y\n+++ b/y\n@@ -1 +1 @@\n-a\n+b\n",
	} {
		if why := Check([]byte(patch)); why != "" {
			t.Errorf("%s: Check = %q, want it accepted", name, why)
		}
	}
	for name, patch := range map[string]string{
		"before a hunk":  "diff --git a/x b/x\n\\ No newline at end of file\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n",
		"after the @@":   "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n\\ No newline at end of file\n-a\n+b\n",
		"twice in a row": "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n\\ No newline at end of file\n",
	} {
		if why := Check([]byte(patch)); !strings.Contains(why, "follows no hunk line") {
			t.Errorf("%s: Check = %q, want it refused", name, why)
		}
	}
	del := "diff --git a/x b/x\ndeleted file mode 100644\nindex 1111111..0000000\n--- a/x\n+++ /dev/null\n@@ -1 +0,0 @@\n-a\n\\ No newline at end of file\n"
	if why := Check([]byte(del)); why != "" {
		t.Errorf("a deleted file without a final newline: Check = %q, want it accepted", why)
	}
}
