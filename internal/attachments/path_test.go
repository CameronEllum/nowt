package attachments

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestPNG(t *testing.T, dir, name string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := 0; x < 4; x++ {
		for y := 0; y < 4; y++ {
			img.Set(x, y, color.RGBA{200, 10, 10, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return p
}

func TestFromPathHappyAndRejectsOutside(t *testing.T) {
	work := t.TempDir()
	img := writeTestPNG(t, work, "shot.png")

	data, mime, name, err := FromPath(img, work, OutputMax)
	if err != nil {
		t.Fatalf("FromPath: %v", err)
	}
	if mime != "image/png" || name != "shot.png" || len(data) == 0 {
		t.Fatalf("unexpected result: mime=%q name=%q bytes=%d", mime, name, len(data))
	}

	// file:// URI form
	uri := "file:///" + strings.TrimPrefix(filepath.ToSlash(img), "/")
	if _, _, _, err := FromPath(uri, work, OutputMax); err != nil {
		t.Fatalf("FromPath via file URI: %v", err)
	}

	// Relative path resolves against workdir
	if _, _, _, err := FromPath("shot.png", work, OutputMax); err != nil {
		t.Fatalf("FromPath relative: %v", err)
	}

	// Outside the allowed roots is refused
	other := t.TempDir()
	outside := writeTestPNG(t, other, "secret.png")
	if _, _, _, err := FromPath(outside, work, OutputMax); err == nil {
		t.Fatalf("expected outside path to be rejected")
	}

	// Non-image is refused
	txt := filepath.Join(work, "notes.txt")
	_ = os.WriteFile(txt, []byte("hello"), 0o600)
	if _, _, _, err := FromPath(txt, work, OutputMax); err == nil {
		t.Fatalf("expected non-image to be rejected")
	}
}

func TestLooksLikeImage(t *testing.T) {
	work := t.TempDir()
	img := writeTestPNG(t, work, "shot.png")
	if !LooksLikeImage(img, work) {
		t.Fatalf("expected png to sniff as image")
	}
	txt := filepath.Join(work, "notes.txt")
	_ = os.WriteFile(txt, []byte("plain text, not an image"), 0o600)
	if LooksLikeImage(txt, work) {
		t.Fatalf("expected text file not to sniff as image")
	}
	if LooksLikeImage("does-not-exist.png", work) {
		t.Fatalf("expected missing path not to sniff as image")
	}
}

func TestWithinRoots(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "a", "b.png")
	_ = os.MkdirAll(filepath.Dir(inside), 0o755)
	_ = os.WriteFile(inside, []byte("x"), 0o600)
	if !WithinRoots(inside, root) {
		t.Fatalf("expected inside path to be within root")
	}
	other := t.TempDir()
	if WithinRoots(filepath.Join(other, "b.png"), root) {
		t.Fatalf("expected foreign path to be outside root")
	}
	if WithinRoots(inside, "") {
		t.Fatalf("empty root must not match anything")
	}
}