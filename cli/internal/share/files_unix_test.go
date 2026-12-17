//go:build linux || darwin

package share

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func addSpecialFiles(t *testing.T, root, secret string) {
	check(t, os.Symlink(secret, filepath.Join(root, "sym")))
	check(t, unix.Mkfifo(filepath.Join(root, "pipe"), 0600))
}
func linkDirectory(t *testing.T, root string) { check(t, os.Symlink(root+"-old", root)) }
func configLink(t *testing.T, path string)    { check(t, os.Symlink("missing", path)) }
func makePublic(t *testing.T, path string)    { check(t, os.Chmod(path, 0666)) }
func verifyEndpoint(t *testing.T, p Paths) {
	fi, err := os.Stat(p.socket())
	check(t, err)
	if fi.Mode().Perm() != 0600 {
		t.Fatal("insecure socket")
	}
}
