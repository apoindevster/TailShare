//go:build windows || darwin

package share

import "os"

func pickerAttributes(item os.DirEntry) bool {
	fi, err := item.Info()
	return err == nil && visible(fi)
}
