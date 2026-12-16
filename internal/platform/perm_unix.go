//go:build !windows

package platform

import (
	"fmt"
	"os"
	"syscall"
)

// EnsurePrivateDir creates dir (and parents) with mode 0700 and tightens permissions if owned by current user.
func EnsurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Getuid() {
		if info.Mode().Perm()&0o077 != 0 {
			_ = os.Chmod(path, 0o700)
		}
	}
	return nil
}

// CheckPrivateFile verifies that path (if it exists) has no group/other permissions.
func CheckPrivateFile(path string) (bool, string) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return true, "not present"
		}
		return false, err.Error()
	}
	perm := info.Mode().Perm()
	if perm&0o077 != 0 {
		return false, fmt.Sprintf("mode %04o is readable by group/others; run chmod 600 %s", perm, path)
	}
	return true, fmt.Sprintf("mode %04o", perm)
}
