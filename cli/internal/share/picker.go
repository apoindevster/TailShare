package share

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// TUI sessions, including SSH, browse with the same no-follow policy as shares.
func PickerEntries(path string) ([]os.DirEntry, error) {
	if filepath.VolumeName(path) != "" && filepath.Dir(path) == path {
		return os.ReadDir(path)
	}
	f, err := openLocal(localPath(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, err
}

func PickerVisible(item os.DirEntry) bool {
	if strings.HasPrefix(item.Name(), ".") || !item.IsDir() && !item.Type().IsRegular() {
		return false
	}
	return pickerAttributes(item)
}
