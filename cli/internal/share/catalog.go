//go:build linux

package share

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
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// Mirror the browser's v1 limits. Only relative names and opaque IDs cross
// the network. Never join a path provided by a remote client.
const (
	maxEntries  = 10000
	maxManifest = 4 << 20
	maxSafeInt  = 1<<53 - 1
)

type Source struct {
	Path      string
	Directory bool
}

type entry struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	local    string
	info     fs.FileInfo
}

type catalog struct {
	Entries []entry
	byID    map[string]entry
	Size    int64
	Files   int
}

var reserved = regexp.MustCompile("(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])([.]|$)")
var unsafeName = regexp.MustCompile(`[\\<>:"|?*\x00-\x1f\x7f-\x{9f}\x{202a}-\x{202e}\x{2066}-\x{2069}]`)

func safeName(s string) bool {
	return s != "" && utf8.ValidString(s) && norm.NFC.IsNormalString(s) && !strings.HasPrefix(s, ".") &&
		!strings.HasSuffix(s, ".") && !strings.HasSuffix(s, " ") && !reserved.MatchString(s) &&
		!unsafeName.MatchString(s) && !strings.Contains(s, "/") && len(utf16.Encode([]rune(s))) <= 255
}

// Never follow a symlink in any component, even if an ancestor is exchanged
// between the directory listing and a later download. O_NONBLOCK avoids FIFOs.
func openLocal(path string) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NOCTTY | unix.O_CLOEXEC | unix.O_NONBLOCK,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func sources(paths []string) ([]Source, error) {
	if len(paths) == 0 || len(paths) > maxEntries {
		return nil, errors.New("select 1 to 10,000 files or directories")
	}
	out := make([]Source, 0, len(paths))
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.Contains(p, "/.") || !safeName(filepath.Base(p)) || unsafeName.MatchString(p) || !utf8.ValidString(p) {
			return nil, errors.New("select a non-hidden file or folder with a portable name")
		}
		info, err := os.Lstat(p)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			return nil, errors.New("source missing, symlink or special file")
		}
		out = append(out, Source{p, info.IsDir()})
	}
	return out, nil
}

// At creation, all explicitly selected paths must be shareable. Later,
// a removed path disappears from the listing until it is restored.
func scan(src []Source, protected []string, creating bool) (*catalog, error) {
	c := &catalog{Entries: []entry{}, byID: map[string]entry{}}
	names := map[string]bool{}
	var walk func(string, string, bool) error
	walk = func(local, virtual string, isDir bool) error {
		for _, dir := range protected {
			if local == dir || strings.HasPrefix(local, dir+"/") {
				return errors.New("TailShare's private directory cannot be shared")
			}
		}
		if len(c.Entries) >= maxEntries || strings.Count(virtual, "/") >= 32 || len(utf16.Encode([]rune(virtual))) > 1024 {
			return errors.New("share exceeds browser file count or path limits")
		}
		required := creating && !strings.Contains(virtual, "/")
		name := strings.ToLower(virtual)
		if names[name] || !safeName(filepath.Base(virtual)) {
			return errors.New("duplicate or unsupported browser path")
		}
		names[name] = true
		f, err := openLocal(local)
		if err != nil {
			if !required && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)) {
				return nil
			}
			return fmt.Errorf("cannot safely open source: %w", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return errors.New("cannot inspect source")
		}
		if info.IsDir() != isDir || (!isDir && (!info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1)) {
			if !required {
				return nil
			}
			return errors.New("source type changed or file has multiple hard links")
		}
		sum := sha256.Sum256([]byte(virtual))
		e := entry{ID: hex.EncodeToString(sum[:16]), Path: virtual, Kind: "directory", local: local}
		if isDir {
			c.Entries = append(c.Entries, e)
			// Bound memory even when a directory contains millions of names.
			for {
				items, err := f.ReadDir(128)
				if err != nil && !errors.Is(err, io.EOF) {
					return errors.New("cannot list a shared directory")
				}
				for _, item := range items {
					if strings.HasPrefix(item.Name(), ".") || !item.IsDir() && !item.Type().IsRegular() {
						continue
					}
					if err := walk(filepath.Join(local, item.Name()), virtual+"/"+item.Name(), item.IsDir()); err != nil {
						return err
					}
				}
				if err != nil {
					break
				}
			}
			return nil
		}
		if info.Size() < 0 || info.Size() > maxSafeInt-c.Size {
			return errors.New("share too large")
		}
		e.Kind = "file"
		e.Size = info.Size()
		e.Modified = max(int64(0), info.ModTime().UnixMilli())
		e.info = info
		c.Entries = append(c.Entries, e)
		c.Size += e.Size
		c.Files++
		c.byID[e.ID] = e
		return nil
	}
	for _, root := range src {
		if err := walk(root.Path, filepath.Base(root.Path), root.Directory); err != nil {
			return nil, err
		}
	}
	sort.Slice(c.Entries, func(i, j int) bool { return c.Entries[i].Path < c.Entries[j].Path })
	raw, err := json.Marshal(c.Entries)
	if err != nil || len(raw) > maxManifest-1024 {
		return nil, errors.New("browser manifest exceeds 4 MiB")
	}
	return c, nil
}

func (e entry) matches(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Nlink == 1 && os.SameFile(info, e.info) && e.Size == info.Size() &&
		info.ModTime().Equal(e.info.ModTime()) && info.Sys().(*syscall.Stat_t).Ctim == e.info.Sys().(*syscall.Stat_t).Ctim
}
