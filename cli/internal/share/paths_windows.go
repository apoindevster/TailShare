package share

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func UserPaths() (Paths, error) {
	base, err := os.UserCacheDir() // LocalAppData, never the roaming profile
	if err != nil {
		return Paths{}, err
	}
	dir := filepath.Join(base, "TailShare")
	return Paths{dir, dir, dir}, nil
}

func userSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}

func privateDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("private directory must be absolute")
	}
	sid, err := userSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	attr := windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(attr))
	if err = windows.CreateDirectory(name, &attr); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || !secureFile(dir, fi, 0077) {
		return errors.New("TailShare requires a private, user-owned directory on a volume with Windows ACLs")
	}
	return nil
}

// An elevated process may default to the Administrators group as owner.
// Set the account and protected DACL atomically, before writing any secrets.
func createPrivateFile(path string) (*os.File, error) {
	sid, err := userSID()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;;FA;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	attr := windows.SecurityAttributes{SecurityDescriptor: sd}
	attr.Length = uint32(unsafe.Sizeof(attr))
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &attr, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !secureFile(path, fi, 0077) {
		f.Close()
		return nil, errors.New("cannot create a private, user-owned TailShare file")
	}
	return f, nil
}

// Reject permissive existing state instead of silently changing its ACL.
func secureFile(path string, fi os.FileInfo, _ os.FileMode) bool {
	return controlledACL(path, fi, false)
}
func trustedList(path string, fi os.FileInfo) bool {
	return controlledACL(path, fi, true)
}
func controlledACL(path string, fi os.FileInfo, public bool) bool {
	if fi.Sys().(*syscall.Win32FileAttributeData).FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	sid, err := userSID()
	if err != nil {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(sid) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		principal := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !principal.Equals(sid) && !(public && (principal.IsWellKnown(windows.WinLocalSystemSid) || principal.IsWellKnown(windows.WinBuiltinAdministratorsSid))) {
			return false
		}
		if fi.IsDir() && ace.Header.AceFlags&(windows.CONTAINER_INHERIT_ACE|windows.OBJECT_INHERIT_ACE) != (windows.CONTAINER_INHERIT_ACE|windows.OBJECT_INHERIT_ACE) {
			return false
		}
	}
	return true
}
func openConfig(path string) (*os.File, error) { return openLocal(path) }
func removeFile(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.DeleteFile(p)
}
