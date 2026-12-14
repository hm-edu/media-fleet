package fleet

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	bundle "github.com/hm-edu/media-fleet"
)

// Everything the program carries with it; see assets.go in the root of
// the source tree.
var assets = bundle.FS

func asset(name string) []byte {
	b, err := assets.ReadFile(name)
	if err != nil {
		panic(err) // a missing embedded file is a build mistake
	}
	return b
}

// entry is one file in a tar stream sent to a router or a build container.
type entry struct {
	name string
	mode int64
	data []byte
}

// tree is a set of files; tar() adds the directories they need.
type tree []entry

func (t *tree) add(name string, mode int64, data []byte) {
	*t = append(*t, entry{name, mode, data})
}

// addAssets copies an embedded directory to the tree below prefix.
func (t *tree) addAssets(dir, prefix string) {
	err := fs.WalkDir(assets, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		t.add(path.Join(prefix, strings.TrimPrefix(p, dir+"/")), 0o644, asset(p))
		return nil
	})
	if err != nil {
		panic(err)
	}
}

// tar writes the tree as a plain ustar archive, the format every tar
// understands (busybox on the routers, GNU tar in the build containers).
func (t tree) tar() []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now().Truncate(time.Second)
	dirs := map[string]bool{}
	for _, e := range t {
		for d := path.Dir(e.name); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	names := make([]string, 0, len(dirs))
	for d := range dirs {
		names = append(names, d)
	}
	sort.Strings(names)
	must := func(err error) {
		if err != nil {
			panic(fmt.Sprintf("tar: %v", err)) // only on names ustar cannot hold
		}
	}
	for _, d := range names {
		must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, ModTime: now, Format: tar.FormatUSTAR}))
	}
	for _, e := range t {
		must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: e.mode, Size: int64(len(e.data)),
			ModTime: now, Format: tar.FormatUSTAR}))
		_, err := tw.Write(e.data)
		must(err)
	}
	must(tw.Close())
	return buf.Bytes()
}

// untar unpacks regular files from a tar stream into dir, ignoring owners.
func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("tar: unsafe path %q", h.Name)
		}
		target := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

// --------------------------------------------------------- relayd ----

// relaydSourceID identifies the relayd package source in this program for a
// target. The compiled package is named after the release and this id, so a
// package built from other patches or for another release is never picked up.
func relaydSourceID(target string) string {
	var names []string
	fs.WalkDir(assets, "relayd", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, "./"+strings.TrimPrefix(p, "relayd/"))
		}
		return err
	})
	sort.Strings(names)
	var b bytes.Buffer
	b.WriteString(target + "\n")
	for _, n := range names {
		b.WriteString(n + "\n")
		b.Write(asset("relayd/" + n[2:]))
	}
	return sha256Hex(b.Bytes())[:12]
}

// relaydPackageName is where the compiled package lives in the source tree
// (and, embedded, in this program).
func relaydPackageName() string {
	return fmt.Sprintf("image/relayd/relayd-%s-%s.apk", fw.Version, relaydSourceID(fw.Target))
}

// relaydPackage loads the compiled relayd that matches the release and the
// package source: one just built in the source tree this program is run
// from, otherwise the one this program was built with.
func relaydPackage() ([]byte, relaydFiles, error) {
	name := relaydPackageName()
	raw, err := os.ReadFile(filepath.FromSlash(name))
	if err != nil {
		raw, err = assets.ReadFile(name)
	}
	if err != nil {
		return nil, relaydFiles{}, fmt.Errorf("this fleet carries no relayd package for OpenWrt %s and its patches (%s). "+
			"In the source tree: fleet build, commit the package, build fleet again", fw.Version, name)
	}
	files, err := unpackRelayd(raw)
	if err != nil {
		return nil, relaydFiles{}, fmt.Errorf("%s: %v", name, err)
	}
	return raw, files, nil
}

// ------------------------------------------------------------ kit ----

// kit is everything that goes to /etc/hm-fleet on a router.
type kit struct {
	files  tree
	relayd relaydFiles
}

func (k kit) tar() []byte { return k.files.tar() }

func (a *app) authorizedKeys() ([]byte, error) {
	data, err := os.ReadFile(a.path(keysFile))
	if err != nil {
		return nil, err
	}
	var keys bytes.Buffer
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err != nil {
			return nil, fmt.Errorf("%s: not a public key line: %.40s...", rel(a.path(keysFile)), line)
		}
		keys.WriteString(line + "\n")
	}
	if keys.Len() == 0 {
		return nil, fmt.Errorf("%s has no key", rel(a.path(keysFile)))
	}
	return keys.Bytes(), nil
}

// genericKit is the part of the kit that is the same for every site; it is
// what the image carries in /usr/share/hm-fleet.
func genericKit() (kit, error) {
	apk, relayd, err := relaydPackage()
	if err != nil {
		return kit{}, err
	}
	var t tree
	t.add("hm-fleet", 0o755, asset("kit/hm-fleet"))
	t.add("relayd.apk", 0o644, apk)
	t.add("relayd.bin.sha256", 0o644, []byte(relayd.binarySHA()+"\n"))
	return kit{t, relayd}, nil
}

// stageKit adds the site's part: its settings and the keys it trusts.
func (a *app) stageKit() (kit, error) {
	keys, err := a.authorizedKeys()
	if err != nil {
		return kit{}, err
	}
	k, err := genericKit()
	if err != nil {
		return kit{}, err
	}
	k.files.add("config", 0o644, a.cfg.Router.shell())
	k.files.add("authorized_keys", 0o644, keys)
	return k, nil
}
