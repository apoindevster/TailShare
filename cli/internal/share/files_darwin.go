package share

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func UserPaths() (Paths, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	dir := filepath.Join(base, "TailShare")
	return Paths{dir, dir, dir}, nil
}

// macOS provides these fixed aliases. Never resolve arbitrary user links.
func localPath(path string) string {
	for _, alias := range []string{"/tmp", "/var"} {
		if strings.HasPrefix(path, alias+"/") {
			if target, err := os.Readlink(alias); err == nil && filepath.Join("/", target) == "/private"+alias {
				return "/private" + path
			}
		}
	}
	return path
}

func changeTime(info os.FileInfo) int64 { return info.Sys().(*syscall.Stat_t).Ctimespec.Nano() }

func openLocal(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW_ANY|unix.O_CLOEXEC|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func visible(fi os.FileInfo) bool {
	return fi.Sys().(*syscall.Stat_t).Flags&unix.UF_HIDDEN == 0
}
