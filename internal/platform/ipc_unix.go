//go:build !windows

package platform

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// LocalEndpoint represents a bound local IPC server (Unix domain socket on POSIX).
type LocalEndpoint struct {
	Listener net.Listener
	AddrPath string
}

// ListenLocal binds a private AF_UNIX socket at endpointPath (mode 0600).
func ListenLocal(endpointPath string) (*LocalEndpoint, error) {
	if err := EnsurePrivateDir(filepath.Dir(endpointPath)); err != nil {
		return nil, err
	}
	// Remove stale socket if not actively accepting connections.
	if _, err := os.Lstat(endpointPath); err == nil {
		conn, dialErr := net.DialTimeout("unix", endpointPath, 150*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("ipc endpoint already active: %s", endpointPath)
		}
		_ = os.Remove(endpointPath)
	}
	ln, err := net.Listen("unix", endpointPath)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(endpointPath, 0o600)
	return &LocalEndpoint{Listener: ln, AddrPath: endpointPath}, nil
}

// Close closes the listener and unlinks the socket file.
func (e *LocalEndpoint) Close() error {
	if e == nil {
		return nil
	}
	var err error
	if e.Listener != nil {
		err = e.Listener.Close()
	}
	if e.AddrPath != "" {
		_ = os.Remove(e.AddrPath)
	}
	return err
}

// DialLocal connects to a local IPC endpoint.
func DialLocal(endpointPath string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", endpointPath, timeout)
}
