package platform

import (
	"fmt"
	"net/url"
	"strings"
)

// ParseFileURLOrPath converts a file:// URI or filesystem path into a normalized
// local path, percent-decoding URIs and fixing Windows /C:/... URL paths.
func ParseFileURLOrPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty file path")
	}
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("invalid file URI: %w", err)
		}
		p := u.Path
		if p == "" && u.Opaque != "" {
			if unesc, uErr := url.PathUnescape(u.Opaque); uErr == nil {
				p = unesc
			} else {
				p = u.Opaque
			}
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			p = "//" + u.Host + p
		}
		s = p
	}
	// Normalize file:///C:/foo -> C:/foo (where url.Parse leaves leading '/')
	if len(s) >= 3 && s[0] == '/' && isASCIILetter(s[1]) && s[2] == ':' {
		s = s[1:]
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("empty file path")
	}
	return s, nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
