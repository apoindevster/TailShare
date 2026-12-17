//go:build linux || darwin

package share

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func privateDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("private directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("TailShare directories must be private and owned by this account (0700)")
	}
	return nil
}

func secureFile(_ string, fi os.FileInfo, mask os.FileMode) bool {
	stat := fi.Sys().(*syscall.Stat_t)
	return stat.Nlink == 1 && fi.Mode().Perm()&mask == 0 && stat.Uid == uint32(os.Geteuid())
}
func createPrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func openConfig(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
func removeFile(path string) error { return syscall.Unlink(path) }
func unsupportedPath(err error) bool {
	return errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)
}
func fileStamp(_ *os.File, fi os.FileInfo) (int64, bool) {
	return changeTime(fi), fi.Sys().(*syscall.Stat_t).Nlink == 1
}

func validVolume(_ string) bool { return true }

func trustedList(path string, fi os.FileInfo) bool { return secureFile(path, fi, 0022) }
