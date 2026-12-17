package share

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func localPath(p string) string { return p }

func validVolume(p string) bool {
	vol := filepath.VolumeName(p)
	if len(vol) != 2 || vol[1] != ':' || !filepath.IsLocal(strings.TrimPrefix(p, vol+"\\")) {
		return false
	}
	root, err := windows.UTF16PtrFromString(vol + "\\")
	if err != nil {
		return false
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE:
		return true
	}
	return false
}

var errReparse = errors.New("reparse points and path aliases cannot be shared")

func unsupportedPath(err error) bool {
	return errors.Is(err, errReparse) || errors.Is(err, windows.ERROR_DIRECTORY)
}

func visible(info os.FileInfo) bool {
	return info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&
		(windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM|windows.FILE_ATTRIBUTE_REPARSE_POINT) == 0
}

// Start with a local drive and open each component relative to the previous
// directory handle. FILE_OPEN_REPARSE_POINT alone only protects the last name.
// Never re-open a validated path by name to read its contents.
func openLocal(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !validVolume(path) || strings.Contains(path[2:], ":") {
		return nil, errReparse
	}
	root, err := windows.UTF16PtrFromString(path[:3])
	if err != nil {
		return nil, err
	}
	const sharing = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(root, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, sharing, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(path[3:], "\\")
	for i, part := range parts {
		name, err := windows.NewNTUnicodeString(part)
		if err != nil {
			windows.CloseHandle(h)
			return nil, err
		}
		attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: h, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE}
		attrs.Length = uint32(unsafe.Sizeof(attrs))
		var status windows.IO_STATUS_BLOCK
		var next windows.Handle
		access := uint32(windows.FILE_GENERIC_READ)
		if i < len(parts)-1 {
			access = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
		}
		err = windows.NtCreateFile(&next, access, &attrs, &status, nil, 0, sharing, windows.FILE_OPEN, windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
		windows.CloseHandle(h)
		if err != nil {
			if errors.Is(err, windows.STATUS_REPARSE_POINT_ENCOUNTERED) {
				return nil, errReparse
			}
			if nt, ok := err.(windows.NTStatus); ok {
				err = nt.Errno()
			}
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
		h = next
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			windows.CloseHandle(h)
			return nil, err
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			windows.CloseHandle(h)
			return nil, errReparse
		}
	}
	// Reject short-name aliases (including aliases of the private state directory).
	buf := make([]uint16, len(path)+8)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil || int(n) >= len(buf) || !strings.EqualFold(windows.UTF16ToString(buf[:n]), `\\?\`+path) {
		windows.CloseHandle(h)
		return nil, errReparse
	}
	return os.NewFile(uintptr(h), path), nil
}

func fileStamp(f *os.File, _ os.FileInfo) (int64, bool) {
	var info windows.ByHandleFileInformation
	h := windows.Handle(f.Fd())
	if windows.GetFileInformationByHandle(h, &info) != nil || info.NumberOfLinks != 1 {
		return 0, false
	}
	// FILE_BASIC_INFO has four LARGE_INTEGER timestamps and a DWORD attribute mask.
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes                          uint32
		Padding                             uint32
	}
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil {
		return 0, false
	}
	return basic.Changed, true
}
