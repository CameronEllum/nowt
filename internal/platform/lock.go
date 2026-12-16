package platform

// WithFileLock acquires an exclusive lock on path for the duration of fn.
func WithFileLock(path string, fn func() error) error {
	l, err := LockFile(path, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = l.Unlock() }()
	return fn()
}
