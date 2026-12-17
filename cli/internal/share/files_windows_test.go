package share

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func addSpecialFiles(t *testing.T, root, secret string) {
	name := filepath.Join(root, "hidden")
	check(t, os.WriteFile(name, nil, 0600))
	ptr, err := windows.UTF16PtrFromString(name)
	check(t, err)
	check(t, windows.SetFileAttributes(ptr, windows.FILE_ATTRIBUTE_HIDDEN))
}
func junction(t *testing.T, dir, link, target string) {
	t.Helper()
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("junction: %v: %s", err, b)
	}
}
func linkDirectory(t *testing.T, root string) {
	junction(t, filepath.Dir(root), "Album", "Album-old")
}
func configLink(t *testing.T, path string) {
	junction(t, filepath.Dir(path), "web-url", "missing")
}
func makePublic(t *testing.T, path string) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;WD)")
	check(t, err)
	acl, _, err := sd.DACL()
	check(t, err)
	check(t, windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
}
func verifyEndpoint(t *testing.T, p Paths) {
	c, err := dialLocal(p)
	check(t, err)
	defer c.Close()
	if !sameUser(c) {
		t.Fatal("wrong pipe owner")
	}
}

func TestWindowsPaths(t *testing.T) {
	for _, p := range []string{`C:\`, `C:\Data\a:secret`, `C:\data\..\private`, `C:\Data\NUL.txt`, `\\server\share\file`, `\\?\C:\Data\file`} {
		if validSourcePath(p) {
			t.Fatalf("unsafe path %q", p)
		}
	}
	if !privatePath(`C:\DATA\private\TailShare\master.key`, `c:\Data\Private\tailshare`) {
		t.Fatal("private path comparison ignored case alias")
	}
}
