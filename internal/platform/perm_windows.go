//go:build windows

package platform

import (
	"os"
)

// EnsurePrivateDir creates dir (and parents) on Windows.
func EnsurePrivateDir(path string) error {
	return os.MkdirAll(path, 0o700)
}

// CheckPrivateFile checks existence and readability on Windows (NTFS permissions are inherited from user profile).
func CheckPrivateFile(path string) (bool, string) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return true, "not present"
		}
		return false, err.Error()
	}
	if info.IsDir() {
		return false, "expected file, found directory"
	}
	return true, "present (Windows NTFS user profile)"
}
