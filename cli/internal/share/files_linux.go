package share

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func changeTime(info os.FileInfo) int64 {
	t := info.Sys().(*syscall.Stat_t).Ctim
	return t.Nano()
}

func localPath(p string) string { return p }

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

func visible(_ os.FileInfo) bool { return true }

func pickerAttributes(_ os.DirEntry) bool { return true }
