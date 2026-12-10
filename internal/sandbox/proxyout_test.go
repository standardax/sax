package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDocker puts a docker on PATH that logs each call's arguments, one call per line, to the
// returned file and plays a daemon well enough for Start, Stop and RunOffline: a docker cp from
// the proxy's ca.pem yields a CA, a cp of a whole folder an empty one, exec prints 1000 (twice for
// the agent's ids, and what ResolvConf prints for it), inspect gives an address on the internal network.
func fakeDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	tars := filepath.Join(dir, "tars")
	if err := os.MkdirAll(tars, 0o755); err != nil {
		t.Fatal(err)
	}
	ca := "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	writeTar(t, filepath.Join(tars, "ca.tar"), "ca.pem", ca)
	writeTar(t, filepath.Join(tars, "out.tar"), "out/", "")
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + log + `"
case "$1" in
create|run)
  case "$*" in *-config-env*) printf '%s' "$SAX_PROXY_CONFIG_0" > "` + dir + `/proxy-config" ;; esac
  n=fakeid rt=runc prev=
  for a in "$@"; do case "$prev" in --name) n=$a ;; --runtime) rt=$a ;; esac; prev=$a; done
  printf '%s\n' "$rt" > "` + dir + `/rt-$n"
  echo fakeid ;;
network)
  if [ "$2" = inspect ]; then
    case "$*" in
    *internal*) echo '{"internal":true,"ipam":[{"Subnet":"172.20.0.0/16"}]}' ;;
    *Containers*) echo "fakeid" ;;
    *) echo '[{"Subnet":"172.20.0.0/16"},{"Subnet":"fd00::/64"}]' ;;
    esac
  fi ;;
info) case "$*" in *Architecture*) echo x86_64 ;; *Runtimes*) echo '{"Default":"runc","Runtimes":{"runc":{"path":"runc"},"runsc":{"path":"/usr/local/bin/runsc","runtimeArgs":["--overlay2=none","--file-access=shared","--file-access-mounts=shared"]}}}' ;; *) echo 4 ;; esac ;;
image) [ ! -e "` + dir + `/no-image" ] || { echo "Error: No such image: $4" >&2; exit 1; } ;;
pull) env > "` + filepath.Join(dir, "pull-env") + `" ;;
exec) case "$*" in *"nonce, proxy, port"*) if [ -n "$FAKE_SELFTEST_AGENT" ]; then printf '%s' "$FAKE_SELFTEST_AGENT"; else printf '%s\n' "$*" | grep -o 'selftest-[0-9a-f]*' | tail -1; fi; exit "${FAKE_SELFTEST_AGENT_CODE:-0}" ;; *-selftest*) printf '%s\n' "$*" > "` + dir + `/selftest-args"; printf '%s' "$FAKE_SELFTEST_PROXY"; exit "${FAKE_SELFTEST_PROXY_CODE:-0}" ;; *resolv.conf*) echo "0:0 644" ;; *"id -u; id -g"*) printf '1000\n1000\n' ;; *) echo 1000 ;; esac ;;
inspect)
  case "$*" in
  *HostConfig.Runtime*)
    for n; do :; done
    case "$n" in *"${FAKE_WRONG_RUNTIME:-no container}"*) echo wrong ;; *) cat "` + dir + `/rt-$n" 2>/dev/null || echo runc ;; esac ;;
  *'json (index .NetworkSettings.Networks'*) echo '{"IPAddress":"172.20.255.254","DNSNames":["dev-x-sc-db","db"]}' ;;
  *NetworkSettings*) printf '{"%s": {"IPAddress": "172.20.0.2"}}\n' "$(grep '^network create --internal' "` + log + `" | tail -1 | awk '{print $NF}')" ;;
  *) echo "true 0" ;;
  esac ;;
cp)
  if [ "$2" = - ] || { [ "$2" = -a ] && [ "$3" = - ]; }; then cat > /dev/null; exit 0; fi
  case "$2" in
  *:` + ProxyOutDir + `/ca.pem) cat "` + filepath.Join(tars, "ca.tar") + `" ;;
  *:` + ProxyOutDir + `) cat "` + filepath.Join(tars, "out.tar") + `" ;;
  *) echo "Error response from daemon: Could not find the file $2" >&2; exit 1 ;;
  esac ;;
esac
exit 0
`
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, bin)
	return log
}

// writeTar writes a tar of one entry: a directory when name ends in /, else a file holding body.
func writeTar(t *testing.T, file, name, body string) {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
	if strings.HasSuffix(name, "/") {
		h.Typeflag, h.Size, h.Mode = tar.TypeDir, 0, 0o755
	}
	if err := tw.WriteHeader(h); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// hostPathMounts lists the arguments of docker create and run calls that would mount a host
// path: a -v/--volume naming a source (src:dst), any --mount but an anonymous volume's.
func hostPathMounts(calls string) []string {
	var bad []string
	for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || (f[0] != "create" && f[0] != "run") {
			continue
		}
		for i := 1; i < len(f); i++ {
			a := f[i]
			val := ""
			switch {
			case a == "-v" || a == "--volume" || a == "--mount":
				if i+1 < len(f) {
					val = f[i+1]
				}
			case strings.HasPrefix(a, "-v=") || strings.HasPrefix(a, "--volume=") || strings.HasPrefix(a, "--mount="):
				val = a[strings.Index(a, "=")+1:]
			default:
				continue
			}
			mount := strings.HasPrefix(a, "--mount")
			if (!mount && strings.Contains(val, ":")) || (mount && (strings.Contains(val, "bind") || strings.Contains(val, "src") || strings.Contains(val, "source"))) {
				bad = append(bad, a+" "+val)
			}
		}
	}
	return bad
}

func TestHostPathMountsSeesThem(t *testing.T) {
	calls := "create --name x -v /sax img\nrun -d -v /tmp/a:/a img\ncreate --mount type=bind,src=/a,dst=/b img\ncreate --volume=/h:/c img\ncp - x:/sax\n"
	if got := hostPathMounts(calls); len(got) != 3 {
		t.Fatalf("got %q", got)
	}
}

// No container the Docker backend creates mounts a host path (a remote daemon has none of
// them): not the proxy's, with its binary and proxy mounts, nor the agent's, nor an offline
// command's, with its workspace, home and mounts. What they need is copied in.
func TestNoHostPathMounts(t *testing.T) {
	log := fakeDocker(t)
	root := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	bin := filepath.Join(root, "sax-proxy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sb, err := Start(ctx, Spec{RunDir: mk("run"), Image: "img", Workspace: mk("work"), Home: mk("home"), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`),
		Mounts:      []Mount{{Host: mk("helper"), Container: "/usr/local/share/helper", ReadOnly: true}},
		ProxyMounts: []Mount{{Host: mk("cassette"), Container: "/sax/mnt/cassette"}, {Host: mk("pages"), Container: "/sax/mnt/pages/0", ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := RunOffline(ctx, OfflineSpec{Image: "img", Workspace: mk("owork"), Home: mk("ohome"), Argv: []string{"true"}, Stdin: []byte("x"),
		Mounts: []Mount{{Host: mk("grading"), Container: "/grading", ReadOnly: true}}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(b)
	if bad := hostPathMounts(calls); len(bad) > 0 {
		t.Errorf("host paths mounted: %q", bad)
	}
	// The other direction: what the mounts were for is copied in.
	for _, want := range []string{"cp - dev-", ":/sax\n", "cp -a - dev-exec-", "-v /sax "} {
		if !strings.Contains(calls, want) {
			t.Errorf("no %q in the calls:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, root) {
		t.Errorf("a host path reached docker's command line:\n%s", calls)
	}
}

func TestCheckOutDir(t *testing.T) {
	if err := CheckOutDir([]byte(`{"out_dir":"/sax/out"}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{`{"out_dir":"/out"}`, `{}`, `nope`} {
		if err := CheckOutDir([]byte(c)); err == nil {
			t.Errorf("%s accepted", c)
		}
	}
	_, err := Start(context.Background(), Spec{RunDir: t.TempDir(), Image: "x", Workspace: t.TempDir(), Home: t.TempDir(), ProxyConfig: []byte(`{"out_dir":"/out"}`)})
	if err == nil || !strings.Contains(err.Error(), "out_dir") {
		t.Fatalf("Start: %v", err)
	}
}

// Saving the proxy's out_dir writes its regular files, never passed-tokens.json, nothing nested
// and nothing but files; reading one file takes a lone regular file of that name.
func TestProxyOutCopies(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name, body string, typ byte) {
		h := &tar.Header{Name: name, Mode: 0o644, Typeflag: typ, Size: int64(len(body))}
		if typ != tar.TypeReg {
			h.Size = 0
		}
		if typ == tar.TypeSymlink {
			h.Linkname = "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(body))
		}
	}
	add("out/", "", tar.TypeDir)
	add("out/requests.jsonl", "{}\n", tar.TypeReg)
	add("out/passed-tokens.json", "REAL", tar.TypeReg)
	add("out/rotated-tokens.json", "REAL", tar.TypeReg)
	add("out/sub/", "", tar.TypeDir)
	add("out/sub/x", "nested", tar.TypeReg)
	add("out/link", "", tar.TypeSymlink)
	tw.Close()
	dir := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "requests.jsonl"), []byte("old"), 0o600)
	if err := writeProxyFiles(bytes.NewReader(b.Bytes()), dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "requests.jsonl")); string(got) != "{}\n" {
		t.Errorf("requests %q", got)
	}
	for _, f := range []string{"passed-tokens.json", "rotated-tokens.json", "sub", "link"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was saved", f)
		}
	}
	var bad bytes.Buffer
	tw = tar.NewWriter(&bad)
	tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg})
	tw.Close()
	if err := writeProxyFiles(bytes.NewReader(bad.Bytes()), dir); err == nil {
		t.Error("an entry outside out/ was taken")
	}

	var one bytes.Buffer
	tw = tar.NewWriter(&one)
	tw.WriteHeader(&tar.Header{Name: "ca.pem", Typeflag: tar.TypeReg, Size: 2, Mode: 0o644})
	tw.Write([]byte("ok"))
	tw.Close()
	if got, err := oneFile(bytes.NewReader(one.Bytes()), "ca.pem"); err != nil || string(got) != "ok" {
		t.Errorf("oneFile %q %v", got, err)
	}
	if _, err := oneFile(bytes.NewReader(one.Bytes()), "issued.json"); err == nil {
		t.Error("oneFile took another name")
	}
	// A stream cut short inside the file is an error, not a shorter file.
	if got, err := oneFile(bytes.NewReader(one.Bytes()[:513]), "ca.pem"); err == nil {
		t.Errorf("a truncated file read as %q", got)
	}
}

// bigOutTar is a tar of out/ holding issued.json and a requests.jsonl of n bytes of lines.
func bigOutTar(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "out/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "out/issued.json", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2})
	tw.Write([]byte("[]"))
	line := strings.Repeat("x", 99) + "\n"
	tw.WriteHeader(&tar.Header{Name: "out/requests.jsonl", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(n)})
	tw.Write([]byte(strings.Repeat(line, n/100)))
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A copy of out_dir cut short inside requests.jsonl (Stop's docker cp killed) leaves no
// requests.jsonl in the run folder, only requests.jsonl.incomplete, and an error naming it.
func TestProxyOutCutShortIsNoFile(t *testing.T) {
	full := bigOutTar(t, 1_000_000)
	dir := filepath.Join(t.TempDir(), "out")
	err := writeProxyFiles(bytes.NewReader(full[:len(full)/2]), dir)
	if err == nil || !strings.Contains(err.Error(), "requests.jsonl"+IncompleteSuffix) {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "requests.jsonl")); err == nil {
		t.Error("a cut requests.jsonl was saved under its own name")
	}
	if st, err := os.Stat(filepath.Join(dir, "requests.jsonl"+IncompleteSuffix)); err != nil || st.Size() == 0 || st.Size() >= 1_000_000 {
		t.Errorf("incomplete copy: %v %v", st, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "issued.json")); string(b) != "[]" {
		t.Errorf("issued %q", b)
	}
	// The whole copy, again, replaces the incomplete one.
	if err := writeProxyFiles(bytes.NewReader(full), dir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "requests.jsonl")); err != nil || st.Size() != 1_000_000 {
		t.Errorf("whole copy: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "requests.jsonl"+IncompleteSuffix)); err == nil {
		t.Error("the incomplete copy outlived a whole one")
	}
}

// A Stop whose copy of the proxy's files stalls (the docker cp of a big requests.jsonl through a
// slow remote daemon, killed) fails, leaves no requests.jsonl, and ReadProxyFile afterwards says
// the file wasn't saved rather than that the proxy never wrote it.
func TestStopStalledCopyIsAnError(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: waits out the copy's idle limit; the full job runs it")
	}
	dir := t.TempDir()
	part := filepath.Join(dir, "part.tar")
	full := bigOutTar(t, 1_000_000)
	if err := os.WriteFile(part, full[:len(full)/3], 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	script := "#!/bin/sh\ncase \"$1 $2\" in\n\"cp proxy:" + ProxyOutDir + "\") cat '" + part + "'; exec sleep 30 ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, bin)
	old := copyIdle
	copyIdle = 2 * time.Second
	defer func() { copyIdle = old }()
	sb := &Sandbox{runDir: filepath.Join(dir, "run"), proxy: "proxy", agent: "agent"}
	start := time.Now()
	err := sb.Stop(context.Background())
	if err == nil || !strings.Contains(err.Error(), errStalled.Error()) {
		t.Fatalf("Stop: %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Errorf("Stop took %s", time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(sb.ProxyOut(), "requests.jsonl")); err == nil {
		t.Error("a cut requests.jsonl was saved under its own name")
	}
	if _, err := sb.ReadProxyFile(context.Background(), "requests.jsonl"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadProxyFile after the failed save: %v", err)
	}
	if b, err := sb.ReadProxyFile(context.Background(), "issued.json"); err != nil || string(b) != "[]" {
		t.Errorf("issued.json, saved whole: %q %v", b, err)
	}
}

// The proxy and the tap sax builds for a run go to the build cache, never into the run folder
// (13 MB in the first run's folder, uploaded and audited with it).
func TestBuildsStayOutOfRunFolders(t *testing.T) {
	fakeDocker(t)
	cache := t.TempDir()
	old := buildCacheRoot
	buildCacheRoot = func() string { return cache }
	t.Cleanup(func() { buildCacheRoot = old })
	proxyBuilds.mu.Lock()
	proxyBuilds.bins = nil
	proxyBuilds.mu.Unlock()
	root := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return d
	}
	wd, _ := os.Getwd()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	run := mk("run")
	sb, err := Start(ctx, Spec{RunDir: run, Image: "img", Workspace: mk("work"), Home: mk("home"), BuildDir: filepath.Join(wd, "..", ".."),
		MCPTap: true, ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(run, "bin")); err == nil {
		t.Error("a build went into the run folder")
	}
	for _, name := range []string{"sax-proxy", "sax-mcp-tap"} {
		m, _ := filepath.Glob(filepath.Join(cache, "*-linux-*", "*", name))
		if len(m) != 1 {
			t.Errorf("%s in the cache: %v", name, m)
		}
	}
}

// An offline command that finishes just inside its timeout still has its writable mounts copied
// back: the copy has its own time.
func TestOfflineCopyBackOutsideTheTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: waits out a real timeout; the full job runs it")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out.tar")
	writeTar(t, out, "out/", "")
	script := `#!/bin/sh
case "$1" in
create) echo fakeid ;;
exec) sleep 1 ;;
cp)
  if [ "$2" = - ] || { [ "$2" = -a ] && [ "$3" = - ]; }; then cat > /dev/null; exit 0; fi
  sleep 1; cat "` + out + `" ;;
esac
exit 0
`
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, bin)
	mk := func(n string) string {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	_, err := RunOffline(context.Background(), OfflineSpec{Image: "img", Workspace: mk("w"), Home: mk("h"), Argv: []string{"true"},
		Timeout: 1500 * time.Millisecond, Mounts: []Mount{{Host: mk("o"), Container: "/out"}}})
	if err != nil {
		t.Fatalf("the copy back was cut by the command's timeout: %v", err)
	}
}

// RunOffline reads cgroup v2 memory.events while the idle container still keeps its cgroup alive,
// so OOM attribution doesn't depend on Docker's State.OOMKilled flag surviving teardown; falls back
// to docker inspect when memory.events isn't available.
func TestOfflineOOMDetection(t *testing.T) {
	cases := []struct {
		name      string
		eventsOut string
		eventsRC  int
		inspect   string
		wantOOM   bool
	}{
		{name: "cgroup v2 oom beats inspect false", eventsOut: "low 0\noom 1\noom_kill 1\n", inspect: "false", wantOOM: true},
		{name: "plain exit 137 not flagged as oom", eventsOut: "low 0\noom 0\noom_kill 0\n", inspect: "true", wantOOM: false},
		{name: "cgroup v1 fallback inspect true", eventsRC: 1, inspect: "true", wantOOM: true},
		{name: "cgroup v1 fallback inspect false", eventsRC: 1, inspect: "false", wantOOM: false},
		{name: "unreadable memory.events falls back to inspect", eventsOut: "garbage\n", inspect: "true", wantOOM: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			evFile := filepath.Join(dir, "memory.events")
			if err := os.WriteFile(evFile, []byte(tc.eventsOut), 0o644); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`#!/bin/sh
case "$1" in
create) echo fakeid ;;
cp) cat > /dev/null ;;
exec)
  for a in "$@"; do
    if [ "$a" = "/sys/fs/cgroup/memory.events" ]; then
      if [ %d -ne 0 ]; then exit %d; fi
      cat %q
      exit 0
    fi
  done
  exit 137 ;;
inspect) echo %q ;;
esac
exit 0
`, tc.eventsRC, tc.eventsRC, evFile, tc.inspect)
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			fakeDockerPath(t, bin)
			mk := func(n string) string {
				p := filepath.Join(dir, n)
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				return p
			}
			res, err := RunOffline(context.Background(), OfflineSpec{
				Image: "img", Workspace: mk("w"), Home: mk("h"),
				Argv:      []string{"node", "-e", "boom"},
				Resources: Resources{Memory: 64 << 20},
			})
			if err != nil {
				t.Fatalf("RunOffline: %v", err)
			}
			if res.ExitCode != 137 {
				t.Fatalf("ExitCode = %d, want 137", res.ExitCode)
			}
			gotOOM := strings.Contains(string(res.Stderr), "ran out of memory (its limit is 64 MiB")
			if gotOOM != tc.wantOOM {
				t.Fatalf("OOM message = %v, want %v (stderr: %q)", gotOOM, tc.wantOOM, res.Stderr)
			}
		})
	}
}

// The docker CLIs' words for "the path isn't there" and "the container isn't there", as each
// supported CLI prints them: a file the proxy hasn't written yet is fs.ErrNotExist, a container
// that's gone isn't.
func TestCopyErrorWords(t *testing.T) {
	for _, msg := range []string{
		"Error response from daemon: Could not find the file /sax/out/spend.json in container dev-x-proxy",    // Docker 23+
		"Error: No such container:path: dev-x-proxy:/sax/out/spend.json",                                      // Docker 20
		`Error: "/sax/out/spend.json" could not be found on container dev-x-proxy: no such file or directory`, // Podman
		"Error response from daemon: no such file or directory",                                               // Podman's Docker API
	} {
		if !cpPathMissing(msg) || cpContainerGone(msg) {
			t.Errorf("not a missing path: %q", msg)
		}
	}
	for _, msg := range []string{
		"Error response from daemon: No such container: dev-x-proxy",
		"Error: No such container: dev-x-proxy",
		`Error: no container with name or ID "dev-x-proxy" found: no such container`,
	} {
		if !cpContainerGone(msg) || cpPathMissing(msg) {
			t.Errorf("not a gone container: %q", msg)
		}
	}
	for _, msg := range []string{
		"Error response from daemon: permission denied",
		"open /home/me/run/proxy/out/spend.json: no such file or directory", // the host's side, not the container's
		"Error response from daemon: creating overlay mount to /var/lib/containers/storage/overlay/x/merged: device or resource busy",
	} {
		if cpPathMissing(msg) {
			t.Errorf("another failure read as a missing path: %q", msg)
		}
	}
	if cpContainerGone("Cannot connect to the Docker daemon") {
		t.Error("another failure read as a gone container")
	}
}

// A save cut short keeps the whole copy already there (the marker a run folder's reuse is refused
// by) and leaves the cut one beside it.
func TestSaveWholeKeepsTheGoodCopy(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := saveWhole(root, "ca.pem", strings.NewReader("whole"), 5); err != nil {
		t.Fatal(err)
	}
	if err := saveWhole(root, "ca.pem", strings.NewReader("cu"), 5); err == nil {
		t.Fatal("a cut copy saved")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "ca.pem")); err != nil || string(b) != "whole" {
		t.Errorf("the good copy: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.pem"+IncompleteSuffix)); err != nil {
		t.Errorf("the cut copy: %v", err)
	}
}

// A copy whose reader fails is stopped, never drained to its end; a copy out of the
// agent's container that stalls mid-tar says it stalled, not that the tar was cut.
func TestCopyErrorPaths(t *testing.T) {
	scriptDocker(t, "yes")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	bad := errors.New("refused")
	rerr, werr, _ := cpOut(ctx, "proxy", ProxyOutDir, func(io.Reader) error { return bad })
	if rerr != bad || werr != nil || time.Since(start) > 5*time.Second {
		t.Errorf("cpOut: %v %v after %s", rerr, werr, time.Since(start))
	}

	dir := t.TempDir()
	part := filepath.Join(dir, "part.tar")
	full := bigOutTar(t, 1_000_000)
	if err := os.WriteFile(part, full[:len(full)/3], 0o644); err != nil {
		t.Fatal(err)
	}
	scriptDocker(t, "cat '"+part+"'; exec sleep 30")
	old := copyIdle
	copyIdle = 2 * time.Second
	defer func() { copyIdle = old }()
	if _, err := copyFrom(context.Background(), "agent", "/sax/out", filepath.Join(dir, "x"), nil); !errors.Is(err, errStalled) {
		t.Errorf("copyFrom: %v", err)
	}
}

// Kill of an agent container that has already stopped or is gone is a kill, in each supported
// CLI's words; any other failure of docker kill is still an error.
func TestKillAlreadyStopped(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$FAKE_KILL_OUT\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, bin)
	s := &Sandbox{agent: "dev-x"}
	for _, out := range []string{
		"Error response from daemon: cannot kill container: dev-x: container 1234 is not running",                         // Docker
		"Error response from daemon: Cannot kill container: dev-x: Container 1234 is not running",                         // older Docker
		"Error response from daemon: No such container: dev-x",                                                            // Docker, removed
		"Error response from daemon: can only kill running containers. 1234 is in state exited: container state improper", // Podman
		`Error: no container with name or ID "dev-x" found: no such container`,                                            // Podman, removed
	} {
		t.Setenv("FAKE_KILL_OUT", out)
		if err := s.Kill(context.Background()); err != nil {
			t.Errorf("Kill of a stopped or gone container (%q): %v", out, err)
		}
	}
	t.Setenv("FAKE_KILL_OUT", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
	if err := s.Kill(context.Background()); err == nil {
		t.Error("Kill without a daemon succeeded")
	}
}

func TestCgroupOOMKills(t *testing.T) {
	for _, tc := range []struct {
		in     string
		n      int
		wantOK bool
	}{
		{"low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\noom_group_kill 0\n", 0, true},
		{"oom 3\noom_kill 3\n", 3, true},
		{"oom_kill 2  \n", 2, true},
		{"oom_group_kill 2\n", 0, false},
		{"oom_kill many\n", 0, false},
		{"", 0, false},
	} {
		if n, ok := cgroupOOMKills([]byte(tc.in)); n != tc.n || ok != tc.wantOK {
			t.Errorf("cgroupOOMKills(%q) = %d, %v, want %d, %v", tc.in, n, ok, tc.n, tc.wantOK)
		}
	}
}

// With a writable mount, RunOffline reads memory.events, then stops the container, then copies
// back; a kill that fails copies back only once Docker says the container isn't running.
func TestOfflineKillBeforeCopyBack(t *testing.T) {
	cases := []struct {
		name       string
		killRC     int
		inspectRC  int
		inspectOut string
		wantLog    string
		wantErr    bool
	}{
		{name: "kill succeeds", wantLog: "exec events kill copyback"},
		{name: "already stopped", killRC: 1, inspectOut: "false", wantLog: "exec events kill running copyback"},
		{name: "still running", killRC: 1, inspectOut: "true", wantLog: "exec events kill running", wantErr: true},
		{name: "inspect fails", killRC: 1, inspectRC: 1, wantLog: "exec events kill running", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			tarFile := filepath.Join(dir, "out.tar")
			writeTar(t, tarFile, "out/", "")
			script := fmt.Sprintf(`#!/bin/sh
log=%q
case "$1" in
create) echo fakeid ;;
exec)
  for a in "$@"; do
    if [ "$a" = "/sys/fs/cgroup/memory.events" ]; then echo events >> "$log"; echo "oom_kill 1"; exit 0; fi
  done
  echo exec >> "$log"; exit 137 ;;
kill)
  echo kill >> "$log"
  if [ %d -ne 0 ]; then echo "Error response from daemon: cannot kill container" >&2; exit %d; fi ;;
inspect)
  case "$3" in
  *Running*) echo running >> "$log"; if [ %d -ne 0 ]; then exit %d; fi; echo %q ;;
  *) echo false ;;
  esac ;;
cp)
  if [ "$2" = - ] || { [ "$2" = -a ] && [ "$3" = - ]; }; then cat > /dev/null; exit 0; fi
  echo copyback >> "$log"; cat %q ;;
esac
exit 0
`, log, tc.killRC, tc.killRC, tc.inspectRC, tc.inspectRC, tc.inspectOut, tarFile)
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			fakeDockerPath(t, bin)
			mk := func(n string) string {
				p := filepath.Join(dir, n)
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				return p
			}
			res, err := RunOffline(context.Background(), OfflineSpec{
				Image: "img", Workspace: mk("w"), Home: mk("h"), Argv: []string{"node", "-e", "boom"},
				Resources: Resources{Memory: 64 << 20}, Mounts: []Mount{{Host: mk("o"), Container: "/out"}},
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("RunOffline error = %v, want error %v", err, tc.wantErr)
			}
			if !strings.Contains(string(res.Stderr), "ran out of memory") {
				t.Errorf("no OOM message: %q", res.Stderr)
			}
			b, rerr := os.ReadFile(log)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if got := strings.Join(strings.Fields(string(b)), " "); got != tc.wantLog {
				t.Errorf("docker calls %q, want %q", got, tc.wantLog)
			}
		})
	}
}
