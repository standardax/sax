package mcp

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// What init reads on stdin, a tar: config.json (a HostConfig) first, then ca.pem (the run's CA)
// if the run has one, then work/..., the starting workspace (directories, regular files and
// symlinks; anything else is left out).
const (
	initConfig = "config.json"
	initCA     = "ca.pem"
	initWork   = "work"
)

// initPaths are where init puts the CA and the workspace in the sidecar.
type initPaths struct {
	CADir      string // the run's CA and the bundle, as the agent has them
	SystemCAs  string // the image's CA bundle, which the run's bundle extends
	ResolvConf string // the resolver's configuration, which HostConfig.DNS replaces
}

// The CA paths are the agent's container's (sandbox.ProxyEnv's): the server's CA variables name
// the same files.
var defaultInitPaths = initPaths{CADir: "/etc/ssl/proxy", SystemCAs: "/etc/ssl/certs/ca-certificates.crt", ResolvConf: "/etc/resolv.conf"}

// The workspace's limits: a tar past them is refused, the server never started.
var (
	initMaxBytes   int64 = 8 << 30
	initMaxEntries       = 1 << 20
)

// WriteHostInit writes init's stdin for cfg: its configuration, the run's CA (nil: none) and the
// starting workspace, work's contents ("": none), each file read without following a symlink.
func WriteHostInit(w io.Writer, cfg HostConfig, ca []byte, work string) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	file := func(name string, body []byte) error {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	if err := file(initConfig, b); err != nil {
		return err
	}
	if len(ca) > 0 {
		if err := file(initCA, ca); err != nil {
			return err
		}
	}
	if work != "" {
		err := filepath.WalkDir(work, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(work, p)
			if err != nil || rel == "." {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			name := initWork + "/" + filepath.ToSlash(rel)
			switch {
			case d.IsDir():
				return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: int64(info.Mode().Perm())})
			case info.Mode()&fs.ModeSymlink != 0:
				link, err := os.Readlink(p)
				if err != nil {
					return err
				}
				return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: link, Mode: 0o777})
			case info.Mode().IsRegular():
				f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
				if err != nil {
					return err
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil || !st.Mode().IsRegular() {
					return fmt.Errorf("%s changed while it was copied", filepath.Base(p))
				}
				if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: int64(st.Mode().Perm()), Size: st.Size()}); err != nil {
					return err
				}
				_, err = io.CopyN(tw, f, st.Size())
				return err
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// HostInit is `mcp-host init`: it reads init's tar from r, installs the run's CA, puts the
// workspace in the server's working directory owned by the server's user, and hands the
// configuration to serve over its control socket, ctl. The configuration is never written to
// disk.
func HostInit(r io.Reader, ctl string) error { return hostInit(r, ctl, defaultInitPaths) }

func hostInit(r io.Reader, ctl string, paths initPaths) error {
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil || h.Name != initConfig || h.Typeflag != tar.TypeReg || h.Size > 16<<20 {
		return errors.New("init: the configuration must come first")
	}
	var cfg HostConfig
	if err := json.NewDecoder(io.LimitReader(tr, 16<<20)).Decode(&cfg); err != nil {
		return fmt.Errorf("init: the configuration: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("init: %w", err)
	}
	name := cfg.User
	if name == "" && os.Geteuid() == 0 {
		name = "agent"
	}
	uid, gid, _, err := serverUser(name)
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}
	dir := cfg.Dir
	if dir == "" {
		dir = "/work"
	}
	var work *os.Root
	defer func() {
		if work != nil {
			work.Close()
		}
	}()
	var total int64
	entries := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("init: %w", err)
		}
		switch {
		case h.Name == initCA && h.Typeflag == tar.TypeReg:
			if h.Size > 1<<20 {
				return errors.New("init: the CA is too big")
			}
			ca, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := installCA(paths, ca); err != nil {
				return fmt.Errorf("init: installing the CA: %w", err)
			}
		case h.Name == initWork+"/" || strings.HasPrefix(h.Name, initWork+"/"):
			rel := strings.TrimSuffix(strings.TrimPrefix(h.Name, initWork+"/"), "/")
			if rel == "" {
				continue
			}
			if entries++; entries > initMaxEntries {
				return errors.New("init: the workspace has too many entries")
			}
			if total += max(h.Size, 0); total > initMaxBytes {
				return errors.New("init: the workspace is too big")
			}
			if work == nil {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
				if err := os.Lchown(dir, uid, gid); err != nil {
					return err
				}
				if work, err = os.OpenRoot(dir); err != nil {
					return err
				}
			}
			if err := writeWork(work, tr, h, rel, uid, gid); err != nil {
				return fmt.Errorf("init: the workspace's %s: %w", rel, err)
			}
		default:
			return fmt.Errorf("init: unexpected entry %q", h.Name)
		}
	}
	if cfg.DNS != "" {
		if err := pointResolver(paths.ResolvConf, cfg.DNS); err != nil {
			return fmt.Errorf("init: pointing the resolver at %s: %w", cfg.DNS, err)
		}
	}
	return hostRequest(ctl, ctlRequest{Op: "init", Config: &cfg})
}

// pointResolver makes host's IPv4 address, looked up now, the only nameserver in resolv: the
// file overwritten in place (a runtime may bind-mount it), 0644, as sandbox.ResolvConf does the
// agent's.
func pointResolver(resolv, host string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return errors.New("no IPv4 address")
	}
	if err := os.WriteFile(resolv, []byte("nameserver "+ips[0].Unmap().String()+"\n"), 0o644); err != nil {
		return err
	}
	return os.Chmod(resolv, 0o644)
}

// writeWork writes one workspace entry at rel in root, owned by uid:gid: a directory, a regular
// file (its permission bits only) or a symlink; anything else is left out.
func writeWork(root *os.Root, tr *tar.Reader, h *tar.Header, rel string, uid, gid int) error {
	rel = filepath.FromSlash(path.Clean(rel))
	if !filepath.IsLocal(rel) {
		return errors.New("leaves the workspace")
	}
	// No entry is written through a symlink, even one that stays in the workspace (os.Root
	// already refuses one that leaves it).
	for d := filepath.Dir(rel); d != "."; d = filepath.Dir(d) {
		if st, err := root.Lstat(d); err == nil && st.Mode()&fs.ModeSymlink != 0 {
			return errors.New("below a symlink")
		}
	}
	if d := filepath.Dir(rel); d != "." {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	clear := func() error {
		st, err := root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.IsDir() {
			return root.RemoveAll(rel)
		}
		return root.Remove(rel)
	}
	perm := fs.FileMode(h.Mode).Perm()
	switch h.Typeflag {
	case tar.TypeDir:
		if st, err := root.Lstat(rel); err != nil || !st.IsDir() {
			if err := clear(); err != nil {
				return err
			}
			if err := root.Mkdir(rel, perm|0o700); err != nil {
				return err
			}
		}
		if err := root.Chmod(rel, perm|0o700); err != nil {
			return err
		}
	case tar.TypeReg:
		if err := clear(); err != nil {
			return err
		}
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm|0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, tr); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	case tar.TypeSymlink:
		if err := clear(); err != nil {
			return err
		}
		if err := root.Symlink(h.Linkname, rel); err != nil {
			return err
		}
	default:
		return nil
	}
	return root.Lchown(rel, uid, gid)
}

// installCA writes the run's CA and the bundle (the image's CAs, then the run's), root's and
// 0644, each beside its place and renamed in.
func installCA(p initPaths, ca []byte) error {
	if err := os.MkdirAll(p.CADir, 0o755); err != nil {
		return err
	}
	sys, err := os.ReadFile(p.SystemCAs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	bundle := append(append(append([]byte(nil), sys...), '\n'), ca...)
	for name, b := range map[string][]byte{"ca.pem": ca, "ca-bundle.pem": bundle} {
		dst := filepath.Join(p.CADir, name)
		if err := os.WriteFile(dst+".tmp", b, 0o644); err != nil {
			return err
		}
		if err := os.Chmod(dst+".tmp", 0o644); err != nil {
			return err
		}
		if err := os.Rename(dst+".tmp", dst); err != nil {
			return err
		}
	}
	return nil
}

// The records' stream (`mcp-host records`): for each record file, its name, then its contents in
// pieces, then an end saying whether every file was written whole.
const (
	frameRecordName byte = 7
	frameRecordData byte = 8
	frameRecordsEnd byte = 9
)

// MaxHostRecords is the most of a sidecar's records read.
const MaxHostRecords = 64 << 20

var recordName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}\.tool-calls\.jsonl$`)

// WriteHostRecords writes dir's record files to w, in name order, at most limit bytes of them in
// all; past it the end says the records were cut.
func WriteHostRecords(w io.Writer, dir string, limit int64) error {
	des, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var names []string
	for _, d := range des {
		if d.Type().IsRegular() && recordName.MatchString(d.Name()) {
			names = append(names, d.Name())
		}
	}
	sort.Strings(names)
	cut := false
	for _, n := range names {
		if limit <= 0 {
			cut = true
			break
		}
		b, err := readCapped(filepath.Join(dir, n), limit)
		if err != nil {
			return err
		}
		if int64(len(b)) > limit {
			b, cut = b[:limit], true
		}
		limit -= int64(len(b))
		if err := writeFrame(w, frameRecordName, []byte(n)); err != nil {
			return err
		}
		for i := 0; i < len(b); i += maxFrame {
			if err := writeFrame(w, frameRecordData, b[i:min(i+maxFrame, len(b))]); err != nil {
				return err
			}
		}
		if cut {
			break
		}
	}
	end := []byte{0}
	if cut {
		end[0] = 1
	}
	return writeFrame(w, frameRecordsEnd, end)
}

// readCapped reads up to limit+1 bytes of a regular file, never following a symlink.
func readCapped(name string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit+1))
}

// ReadHostRecords reads WriteHostRecords' stream from r, at most limit bytes of records, giving
// each file's name and contents to fn; cut says the records were cut. A stream that breaks off
// before its end, names a file that isn't a record, or holds more than limit, is an error.
func ReadHostRecords(r io.Reader, limit int64, fn func(name string, b []byte) error) (cut bool, err error) {
	var name string
	var cur bytes.Buffer
	flush := func() error {
		if name == "" {
			return nil
		}
		err := fn(name, cur.Bytes())
		name = ""
		cur.Reset()
		return err
	}
	var total int64
	for {
		typ, p, err := readFrame(r, maxFrame)
		if err != nil {
			return false, fmt.Errorf("the records ended early: %w", err)
		}
		switch typ {
		case frameRecordName:
			if err := flush(); err != nil {
				return false, err
			}
			if !recordName.MatchString(string(p)) {
				return false, fmt.Errorf("%q isn't a record's name", p)
			}
			name = string(p)
		case frameRecordData:
			if name == "" {
				return false, errFrame
			}
			if total += int64(len(p)); total > limit {
				return false, errors.New("the records are over the limit")
			}
			cur.Write(p)
		case frameRecordsEnd:
			if len(p) != 1 {
				return false, errFrame
			}
			return p[0] == 1, flush()
		default:
			return false, errFrame
		}
	}
}
