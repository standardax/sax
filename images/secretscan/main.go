// Command secretscan reads an image as a tar on stdin and lists every file holding something
// shaped like a credential, by path and kind, never the match itself; it exits 1 if it found any.
// make -C images push runs it on each image before pushing, on `docker save`'s tar: every layer
// (a file a later layer deletes is still in the image) and the image's config (its ENV, labels
// and history), each tar inside it (gzipped or not) read as the files it holds, a gzipped file in a
// layer read uncompressed, and a JSON file (the config) searched decoded as well. A flat tar of the
// filesystem (docker export) works too.
//
//	docker save <image> | go run ./images/secretscan [-values VAR,VAR...] [-allow path-regexp]
//
// -values names variables whose values are searched for exactly (the keys a vault holds); their
// values are read from the environment, never from the command line. -allow skips files whose
// path matches (test fixtures a package ships) for the shapes; the exact values are searched for
// in every file; a layer's files are matched by their path in the layer. Every file is searched
// whole, whatever its size.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// shapes are credentials' well-known shapes, each holding the whole credential in its first group
// (cutSecrets cuts that group, so an inner alternation must not capture).
var shapes = map[string]*regexp.Regexp{
	"anthropic key":  regexp.MustCompile(`(sk-ant-(?:api|admin|oat)[0-9]{2}-[A-Za-z0-9_-]{40,})`),
	"openai key":     regexp.MustCompile(`(sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{40,})`),
	"github token":   regexp.MustCompile(start + `(gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{60,})` + end),
	"aws key id":     regexp.MustCompile(start + `((?:AKIA|ASIA)[0-9A-Z]{16})` + end),
	"google api key": regexp.MustCompile(start + `(AIza[0-9A-Za-z_-]{35})` + end),
	"slack token":    regexp.MustCompile(start + `(xox[baprs]-[0-9]{6,}-[0-9A-Za-z-]{10,})`),
	"stripe key":     regexp.MustCompile(start + `([sr]k_live_[0-9A-Za-z]{24,})` + end),
	"private key":    regexp.MustCompile(`(-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----\r?\n[A-Za-z0-9+/=]{40,})`), // with a body: libraries hold the bare header
	"modal token":    regexp.MustCompile(start + `(a[ks]-[A-Za-z0-9]{22})` + end),                                                       // exactly 22, and mixed (mixedClasses)
}

// start is where a shape may begin: the text's start, or after a character that isn't a letter or
// a digit. Unlike \b, it lets a prefix follow an underscore (TOKEN_ghp_…). end is the same after a
// fixed-length shape (ghp_…_prod).
const (
	start = `(?:^|[^A-Za-z0-9])`
	end   = `(?:$|[^A-Za-z0-9])`
)

// mixedClasses lists the shapes whose matches must mix digits, uppercase and lowercase letters, as
// real tokens of that kind do: without it, a word-like identifier of the right length (a lint
// rule's name in a compiled program, "as-…") reads as a Modal token.
var mixedClasses = map[string]bool{"modal token": true}

// matchShape reports whether b holds a match of the shape named k.
func matchShape(k string, b []byte) bool {
	if !mixedClasses[k] {
		return shapes[k].Match(b)
	}
	for _, m := range shapes[k].FindAllSubmatch(b, -1) {
		if mixed(m[1][3:]) {
			return true
		}
	}
	return false
}

// mixed reports whether b has a digit, an uppercase and a lowercase ASCII letter.
func mixed(b []byte) bool {
	var d, u, l bool
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			d = true
		case c >= 'A' && c <= 'Z':
			u = true
		case c >= 'a' && c <= 'z':
			l = true
		}
	}
	return d && u && l
}

func main() {
	values := flag.String("values", "", "comma-separated names of variables whose values are searched for exactly")
	allow := flag.String("allow", "", "a regular expression of paths to skip for the shapes")
	flag.Parse()
	var exact [][]byte
	for _, name := range strings.Split(*values, ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		v := strings.TrimSpace(os.Getenv(name)) // a trailing newline would hide the bare key
		if len(v) < 8 {
			fmt.Fprintf(os.Stderr, "secretscan: %s is unset or too short to search for\n", name)
			os.Exit(2)
		}
		exact = append(exact, []byte(v))
	}
	var skip *regexp.Regexp
	if *allow != "" {
		skip = regexp.MustCompile(*allow)
	}
	files, found, err := scan(os.Stdin, os.Stdout, exact, skip)
	if err != nil {
		fmt.Fprintln(os.Stderr, "secretscan:", err)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "secretscan: %d files scanned, %d findings\n", files, found)
	if found > 0 {
		os.Exit(1)
	}
}

// overlap is how much of a chunk's end is searched again with the next: more than any shape's
// shortest match, so one that straddles two chunks is found.
const overlap = 4 << 10

// scan reads a tar from r and writes a line to out for each regular file that holds one of exact
// (in any file) or one of shapes (in a file skip doesn't match), naming the file and the kind,
// never what matched; a path that itself holds one is printed with it cut out. A file that is
// itself a tar (an image's layer, gzipped or not) is read as the files it holds, each matched by
// its path in the layer and printed after the layer's. Files are read in chunks, so a file of any
// size is searched whole.
func scan(r io.Reader, out io.Writer, exact [][]byte, skip *regexp.Regexp) (files, found int, err error) {
	kinds := make([]string, 0, len(shapes))
	for k := range shapes {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	s := &scanner{out: out, exact: exact, skip: skip, kinds: kinds}
	err = s.tar(r, "", 0)
	return s.files, s.found, err
}

// maxDepth is how deep tars inside tars are read: an image's tar holds layers, which hold files;
// a tar among a layer's files is searched as it is, a gzip uncompressed.
const maxDepth = 1

type scanner struct {
	out          io.Writer
	exact        [][]byte
	skip         *regexp.Regexp
	kinds        []string
	files, found int
}

// tar scans each regular file of the tar r, its names printed after prefix.
func (s *scanner) tar(r io.Reader, prefix string, depth int) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", strings.TrimSuffix(prefix, ": "), err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if err := s.file(tr, h.Name, prefix, depth); err != nil {
			return err
		}
	}
}

// file scans one file, or the files it holds when it's a tar (gzipped or not) and depth allows. A
// gzip inside a layer (a changelog.gz) is searched uncompressed; a JSON file is searched decoded
// too (searchDecoded).
func (s *scanner) file(r io.Reader, name, prefix string, depth int) error {
	br := bufio.NewReaderSize(r, 1<<16)
	shown := prefix + cutSecrets(name, s.exact)
	gzipped := false
	if head, _ := br.Peek(512); len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b && depth <= maxDepth {
		// A gzipped blob (a layer as the containerd image store keeps it, or a compressed file
		// in a layer). A header that doesn't parse isn't gzip: it's searched as it is.
		if _, err := gzip.NewReader(bytes.NewReader(head)); err == nil || depth < maxDepth {
			zr, err := gzip.NewReader(br)
			if err != nil {
				return fmt.Errorf("%s: %w", shown, err)
			}
			defer zr.Close()
			br = bufio.NewReaderSize(zr, 1<<16)
			gzipped = true
		}
	}
	if head, _ := br.Peek(512); depth < maxDepth && isTar(head) {
		return s.tar(br, shown+": ", depth+1)
	}
	s.files++
	useShapes := s.skip == nil || !s.skip.MatchString(name)
	var in io.Reader = br
	var pw *io.PipeWriter
	var decoded <-chan searched
	if head, _ := br.Peek(64); looksJSON(head) {
		// Searched raw and, as it's read, decoded: every string of the document, whatever its size.
		var pr *io.PipeReader
		pr, pw = io.Pipe()
		in = io.TeeReader(br, pw)
		decoded = searchDecoded(pr, s.exact, s.kinds, useShapes)
	}
	hits, kindsFound, err := search(in, s.exact, s.kinds, useShapes)
	if pw != nil {
		pw.CloseWithError(err)
		d := <-decoded
		hits, kindsFound = union(hits, d.hits), union(kindsFound, d.kinds)
		slices.Sort(hits)
		slices.Sort(kindsFound)
	}
	if err != nil && gzipped && depth == maxDepth {
		// A compressed file in a layer that doesn't decompress whole: what's in the rest can't
		// be searched, so it's a finding (fail closed), not an error that stops the scan.
		fmt.Fprintf(s.out, "%s: a gzip that doesn't decompress (%v)\n", shown, err)
		s.found++
		return nil
	}
	if err != nil {
		return err
	}
	for _, i := range hits {
		fmt.Fprintf(s.out, "%s: the value of a -values variable (#%d)\n", shown, i+1)
		s.found++
	}
	for _, k := range kindsFound {
		fmt.Fprintf(s.out, "%s: %s\n", shown, k)
		s.found++
	}
	return nil
}

// looksJSON reports whether head starts, after white space, like a JSON object or array.
func looksJSON(head []byte) bool {
	head = bytes.TrimLeft(head, " \t\r\n")
	return len(head) > 0 && (head[0] == '{' || head[0] == '[')
}

// searched is what search found.
type searched struct {
	hits  []int
	kinds []string
}

// searchDecoded searches the strings (keys and values) of the JSON document read from r, decoded
// and one per line, as search does; it reads r to its end whether or not it's JSON, so a writer
// feeding it never blocks, and sends what it found once r ends.
func searchDecoded(r io.Reader, exact [][]byte, kinds []string, useShapes bool) <-chan searched {
	out := make(chan searched, 1)
	sr, sw := io.Pipe()
	go func() {
		d := json.NewDecoder(r)
		for {
			tok, err := d.Token()
			if err != nil {
				break
			}
			if str, ok := tok.(string); ok {
				if _, err := sw.Write(append([]byte(str), '\n')); err != nil {
					break
				}
			}
		}
		io.Copy(io.Discard, r)
		sw.Close()
	}()
	go func() {
		hits, found, _ := search(sr, exact, kinds, useShapes)
		io.Copy(io.Discard, sr)
		out <- searched{hits, found}
	}()
	return out
}

// union is a with b's elements it doesn't have.
func union[T comparable](a, b []T) []T {
	for _, v := range b {
		if !slices.Contains(a, v) {
			a = append(a, v)
		}
	}
	return a
}

// isTar reports whether head is the start of a tar: ustar's magic at offset 257.
func isTar(head []byte) bool {
	return len(head) >= 262 && string(head[257:262]) == "ustar"
}

// search reads r in chunks, each searched with the end of the one before it, and returns the
// indexes of exact's values it holds and, with useShapes, the kinds of shapes it matches.
func search(r io.Reader, exact [][]byte, kinds []string, useShapes bool) ([]int, []string, error) {
	keep := overlap
	for _, v := range exact {
		keep = max(keep, len(v)-1)
	}
	hit := make([]bool, len(exact))
	kindHit := map[string]bool{}
	buf := make([]byte, 0, keep+(1<<20))
	chunk := make([]byte, 1<<20)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			for i, v := range exact {
				if !hit[i] && bytes.Contains(buf, v) {
					hit[i] = true
				}
			}
			if useShapes {
				for _, k := range kinds {
					if !kindHit[k] && matchShape(k, buf) {
						kindHit[k] = true
					}
				}
			}
			if len(buf) > keep {
				buf = append(buf[:0], buf[len(buf)-keep:]...)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
	}
	var hits []int
	for i, h := range hit {
		if h {
			hits = append(hits, i)
		}
	}
	var found []string
	for _, k := range kinds {
		if kindHit[k] {
			found = append(found, k)
		}
	}
	return hits, found, nil
}

// cutSecrets is a path with every exact value and shape match in it replaced by [cut]: what
// matchShape would find (a Modal-shaped name that doesn't mix classes stays). A shape's match can
// take the character before the next credential (start, end), so the cut repeats until nothing
// changes.
func cutSecrets(name string, exact [][]byte) string {
	for _, v := range exact {
		name = strings.ReplaceAll(name, string(v), "[cut]")
	}
	for prev := ""; prev != name; {
		prev = name
		for k, re := range shapes {
			name = re.ReplaceAllStringFunc(name, func(m string) string {
				sub := re.FindStringSubmatchIndex(m)
				g0, g1 := sub[2], sub[3]
				if mixedClasses[k] && !mixed([]byte(m[g0+3:g1])) {
					return m
				}
				return m[:g0] + "[cut]" + m[g1:]
			})
		}
	}
	return name
}
