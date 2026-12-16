//go:build windows

package platform

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type winIPCEndpointFile struct {
	Addr  string `json:"addr"`
	Token string `json:"token"`
}

// LocalEndpoint binds a loopback TCP socket on Windows and stores addr+secret token in endpointPath.
type LocalEndpoint struct {
	Listener net.Listener
	AddrPath string
	Token    string
}

type tokenConn struct {
	net.Conn
}

// ListenLocal binds 127.0.0.1:0 and writes an authenticated descriptor to endpointPath.
func ListenLocal(endpointPath string) (*LocalEndpoint, error) {
	if err := EnsurePrivateDir(filepath.Dir(endpointPath)); err != nil {
		return nil, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(buf)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(winIPCEndpointFile{Addr: ln.Addr().String(), Token: token})
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	if err := AtomicWriteFile(endpointPath, raw, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &LocalEndpoint{
		Listener: &authListener{Listener: ln, token: token},
		AddrPath: endpointPath,
		Token:    token,
	}, nil
}

type authListener struct {
	net.Listener
	token string
}

func (l *authListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		expectedLen := len(l.token) + 1
		buf := make([]byte, expectedLen)
		if _, err := io.ReadFull(c, buf); err != nil {
			_ = c.Close()
			continue
		}
		_ = c.SetReadDeadline(time.Time{})
		if strings.TrimSuffix(string(buf), "\n") != l.token {
			_ = c.Close()
			continue
		}
		return c, nil
	}
}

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

// DialLocal reads the descriptor at endpointPath, connects over loopback, and sends the auth token.
func DialLocal(endpointPath string, timeout time.Duration) (net.Conn, error) {
	raw, err := os.ReadFile(endpointPath)
	if err != nil {
		return nil, err
	}
	var desc winIPCEndpointFile
	if err := json.Unmarshal(raw, &desc); err != nil || desc.Addr == "" || desc.Token == "" {
		return nil, fmt.Errorf("invalid ipc descriptor at %s", endpointPath)
	}
	c, err := net.DialTimeout("tcp", desc.Addr, timeout)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(c, desc.Token+"\n"); err != nil {
		_ = c.Close()
		return nil, err
	}
	return &tokenConn{Conn: c}, nil
}
