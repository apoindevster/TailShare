package main

import "golang.org/x/sys/windows"

func drives() directory {
	mask, err := windows.GetLogicalDrives()
	d := directory{err: err}
	for letter := 'A'; letter <= 'Z'; letter++ {
		if mask&(1<<(letter-'A')) == 0 {
			continue
		}
		name := string(letter) + ":"
		root, _ := windows.UTF16PtrFromString(name + "\\")
		switch windows.GetDriveType(root) {
		case windows.DRIVE_REMOVABLE, windows.DRIVE_FIXED:
			d.files = append(d.files, name+"/")
		}
	}
	return d
}
