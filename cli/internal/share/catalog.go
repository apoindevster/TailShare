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
	"unicode/utf16"
	"unicode/utf8"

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
	stamp    int64
}

type catalog struct {
	Entries []entry
	byID    map[string]int
	Size    int64
	Files   int
}

var errPrivatePath = errors.New("TailShare's private directory cannot be shared")
var reserved = regexp.MustCompile("(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])([.]|$)")
var unsafeName = regexp.MustCompile(`[\\<>:"|?*\x00-\x1f\x7f-\x{9f}\x{202a}-\x{202e}\x{2066}-\x{2069}]`)

// Browser limits count UTF-16 units. UTF-8 byte length is an upper bound.
func fitsUTF16(s string, limit int) bool {
	if len(s) <= limit {
		return true
	}
	for _, r := range s {
		limit -= utf16.RuneLen(r)
		if limit < 0 {
			return false
		}
	}
	return true
}

func safeName(s string) bool {
	return s != "" && utf8.ValidString(s) && norm.NFC.IsNormalString(s) && !strings.HasPrefix(s, ".") &&
		!strings.HasSuffix(s, ".") && !strings.HasSuffix(s, " ") && !reserved.MatchString(s) &&
		!unsafeName.MatchString(s) && !strings.Contains(s, "/") && fitsUTF16(s, 255)
}

// Validate native path components separately from the drive and separators.
// Keep the actual disk spelling for opens, but normalize browser paths to NFC.
func validSourcePath(p string) bool {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || !validVolume(p) {
		return false
	}
	relative := strings.TrimPrefix(strings.TrimPrefix(p, filepath.VolumeName(p)), string(filepath.Separator))
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		if !utf8.ValidString(component) || !safeName(norm.NFC.String(component)) {
			return false
		}
	}
	return true
}

func sources(paths []string) ([]Source, error) {
	if len(paths) == 0 || len(paths) > maxEntries {
		return nil, errors.New("select 1 to 10,000 files or directories")
	}
	out := make([]Source, 0, len(paths))
	for _, p := range paths {
		p = localPath(p)
		if !validSourcePath(p) {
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
	c := &catalog{Entries: []entry{}}
	names := map[string]bool{}
	// A volume alias (for example the macOS Data volume) can give a private
	// directory a second absolute spelling. Compare directory identities too.
	var privateDirs []fs.FileInfo
	for _, dir := range protected {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, errors.New("cannot verify TailShare's private directory")
		}
		privateDirs = append(privateDirs, info)
	}
	isPrivate := func(info fs.FileInfo) bool {
		for _, dir := range privateDirs {
			if os.SameFile(info, dir) {
				return true
			}
		}
		return false
	}

	var walk func(string, string, bool) error
	walk = func(local, virtual string, isDir bool) error {
		if isDir {
			for _, dir := range protected {
				if strings.EqualFold(norm.NFC.String(local), norm.NFC.String(dir)) {
					return errPrivatePath
				}
			}
		}
		if len(c.Entries) >= maxEntries || strings.Count(virtual, "/") >= 32 || !fitsUTF16(virtual, 1024) {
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
			if !required && (errors.Is(err, fs.ErrNotExist) || unsupportedPath(err)) {
				return nil
			}
			return fmt.Errorf("cannot safely open source: %w", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return errors.New("cannot inspect source")
		}
		// The root's ancestors are checked once below. Every nested directory
		// is checked by identity before we descend into it.
		if isDir && isPrivate(info) {
			return errPrivatePath
		}
		var stamp int64
		ok := true
		if !isDir {
			stamp, ok = fileStamp(f, info)
		}
		if !visible(info) || info.IsDir() != isDir || (!isDir && (!info.Mode().IsRegular() || !ok)) {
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
					if err := walk(filepath.Join(local, item.Name()), virtual+"/"+norm.NFC.String(item.Name()), item.IsDir()); err != nil {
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
		e.stamp = stamp
		c.Entries = append(c.Entries, e)
		c.Size += e.Size
		c.Files++
		return nil
	}
	for _, root := range src {
		for _, dir := range protected {
			if privatePath(root.Path, dir) {
				return nil, errPrivatePath
			}
		}
		if len(privateDirs) > 0 {
			for parent := filepath.Dir(root.Path); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
				info, err := os.Lstat(parent)
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, errors.New("cannot verify source directory")
				}
				if err == nil && isPrivate(info) {
					return nil, errPrivatePath
				}
			}
		}
		if err := walk(root.Path, norm.NFC.String(filepath.Base(root.Path)), root.Directory); err != nil {
			return nil, err
		}
	}
	sort.Slice(c.Entries, func(i, j int) bool { return c.Entries[i].Path < c.Entries[j].Path })
	// Index the final sorted slice instead of duplicating every file record.
	c.byID = make(map[string]int, c.Files)
	for i := range c.Entries {
		if e := &c.Entries[i]; e.Kind == "file" {
			c.byID[e.ID] = i
		}
	}
	raw, err := json.Marshal(c.Entries)
	if err != nil || len(raw) > maxManifest-1024 {
		return nil, errors.New("browser manifest exceeds 4 MiB")
	}
	return c, nil
}

func (e entry) matches(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || !visible(info) || !info.Mode().IsRegular() || e.Size != info.Size() || !info.ModTime().Equal(e.info.ModTime()) || !os.SameFile(info, e.info) {
		return false
	}
	stamp, ok := fileStamp(f, info)
	return ok && stamp == e.stamp
}

// Compare complete components, including case and Unicode aliases on common
// macOS and Windows volumes. Never expose TailShare state under a different case.
func privatePath(local, dir string) bool {
	local = norm.NFC.String(local)
	dir = norm.NFC.String(dir)
	for {
		if strings.EqualFold(local, dir) {
			return true
		}
		parent := filepath.Dir(local)
		if parent == local {
			return false
		}
		local = parent
	}
}
