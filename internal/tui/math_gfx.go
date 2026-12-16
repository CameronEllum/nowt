package tui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"freehand/internal/platform"
)

// DetectGraphicsProtocol inspects terminal environment variables to choose
// "kitty", "sixel", or "" (unsupported / plain terminal).
func DetectGraphicsProtocol() string {
	term := strings.ToLower(os.Getenv("TERM"))
	termProg := strings.ToLower(os.Getenv("TERM_PROGRAM"))

	if os.Getenv("KITTY_WINDOW_ID") != "" || term == "xterm-kitty" ||
		termProg == "kitty" || termProg == "ghostty" || termProg == "wezterm" {
		return "kitty"
	}
	if os.Getenv("WT_SESSION") != "" ||
		strings.Contains(term, "sixel") ||
		strings.Contains(term, "foot") ||
		strings.Contains(term, "mlterm") ||
		strings.Contains(term, "yaft") {
		return "sixel"
	}
	return ""
}

// IsGraphicsLine returns true when a rendered line holds a raw Sixel DCS or Kitty APC sequence.
func IsGraphicsLine(s string) bool {
	trim := strings.TrimLeft(s, " ")
	if strings.HasPrefix(trim, "\x1b_G") {
		return true
	}
	if strings.HasPrefix(trim, "\x1bP") {
		limit := len(trim)
		if limit > 24 {
			limit = 24
		}
		return strings.Contains(trim[:limit], "q")
	}
	return false
}

// DetectMathRenderer reports which local external tool can turn LaTeX math into PNG.
func DetectMathRenderer(customCmd string) (kind, location string) {
	if strings.TrimSpace(customCmd) != "" {
		return "custom", customCmd
	}
	if p, err := exec.LookPath("typst"); err == nil {
		return "typst", p
	}
	if p, err := exec.LookPath("pdflatex"); err == nil {
		if conv, err := exec.LookPath("pdftoppm"); err == nil {
			return "pdflatex+pdftoppm", p + " / " + conv
		}
		if conv, err := exec.LookPath("magick"); err == nil {
			return "pdflatex+magick", p + " / " + conv
		}
	}
	if p, err := exec.LookPath("tectonic"); err == nil {
		if conv, err := exec.LookPath("pdftoppm"); err == nil {
			return "tectonic+pdftoppm", p + " / " + conv
		}
		if conv, err := exec.LookPath("magick"); err == nil {
			return "tectonic+magick", p + " / " + conv
		}
	}
	return "", ""
}

// EncodeKittyPNG encodes PNG bytes using the Kitty Graphics Protocol APC chunks.
func EncodeKittyPNG(pngData []byte, rows int) string {
	if len(pngData) == 0 {
		return ""
	}
	b64 := base64.StdEncoding.EncodeToString(pngData)
	const chunkSize = 4096
	var out strings.Builder
	for pos := 0; pos < len(b64); pos += chunkSize {
		end := pos + chunkSize
		more := 1
		if end >= len(b64) {
			end = len(b64)
			more = 0
		}
		if pos == 0 {
			if rows > 0 {
				fmt.Fprintf(&out, "\x1b_Ga=T,f=100,r=%d,m=%d;%s\x1b\\", rows, more, b64[pos:end])
			} else {
				fmt.Fprintf(&out, "\x1b_Ga=T,f=100,m=%d;%s\x1b\\", more, b64[pos:end])
			}
		} else {
			fmt.Fprintf(&out, "\x1b_Gm=%d;%s\x1b\\", more, b64[pos:end])
		}
	}
	return out.String()
}

// EncodeSixel encodes an RGBA image into a compact transparent-background Sixel DCS payload.
func EncodeSixel(img image.Image) string {
	if img == nil {
		return ""
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}

	type rgbKey struct{ r, g, b uint8 }
	palette := make([]rgbKey, 0, 16)
	palIdx := map[rgbKey]int{}
	// Quantize to 4-bit per channel so anti-aliased text compresses cleanly into <= 16 palette slots.
	quant := func(c color.Color) (rgbKey, bool) {
		nrgba := color.NRGBAModel.Convert(c).(color.NRGBA)
		if nrgba.A < 32 {
			return rgbKey{}, false
		}
		k := rgbKey{
			r: (nrgba.R >> 4) * 17,
			g: (nrgba.G >> 4) * 17,
			b: (nrgba.B >> 4) * 17,
		}
		return k, true
	}

	grid := make([]int, w*h)
	for i := range grid {
		grid[i] = -1
	}

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			k, ok := quant(img.At(bounds.Min.X+x, bounds.Min.Y+y))
			if !ok {
				continue
			}
			idx, exists := palIdx[k]
			if !exists {
				if len(palette) >= 16 {
					// Pick nearest existing palette color
					best := 0
					bestDist := 1 << 30
					for pi, p := range palette {
						dr := int(p.r) - int(k.r)
						dg := int(p.g) - int(k.g)
						db := int(p.b) - int(k.b)
						d := dr*dr + dg*dg + db*db
						if d < bestDist {
							bestDist = d
							best = pi
						}
					}
					idx = best
				} else {
					idx = len(palette)
					palette = append(palette, k)
					palIdx[k] = idx
				}
			}
			grid[y*w+x] = idx
		}
	}

	if len(palette) == 0 {
		return ""
	}

	var out strings.Builder
	// P2=1 means pixels not set remain transparent background; Ph;Pv sets raster size.
	fmt.Fprintf(&out, "\x1bP0;1q\"1;1;%d;%d", w, h)
	for i, c := range palette {
		fmt.Fprintf(&out, "#%d;2;%d;%d;%d", i, int(c.r)*100/255, int(c.g)*100/255, int(c.b)*100/255)
	}

	bands := (h + 5) / 6
	for band := 0; band < bands; band++ {
		y0 := band * 6
		bandHasColor := make([]bool, len(palette))
		for dy := 0; dy < 6 && y0+dy < h; dy++ {
			rowOff := (y0 + dy) * w
			for x := 0; x < w; x++ {
				if ci := grid[rowOff+x]; ci >= 0 {
					bandHasColor[ci] = true
				}
			}
		}
		firstColor := true
		for ci := range palette {
			if !bandHasColor[ci] {
				continue
			}
			if !firstColor {
				out.WriteByte('$') // graphics CR (same band)
			}
			firstColor = false
			fmt.Fprintf(&out, "#%d", ci)

			runCh := byte(0)
			runLen := 0
			flushRun := func() {
				if runLen == 0 {
					return
				}
				if runLen >= 4 {
					fmt.Fprintf(&out, "!%d%c", runLen, runCh)
				} else {
					for r := 0; r < runLen; r++ {
						out.WriteByte(runCh)
					}
				}
				runLen = 0
			}
			for x := 0; x < w; x++ {
				mask := byte(0)
				for dy := 0; dy < 6 && y0+dy < h; dy++ {
					if grid[(y0+dy)*w+x] == ci {
						mask |= 1 << uint(dy)
					}
				}
				ch := mask + 63
				if ch == runCh {
					runLen++
				} else {
					flushRun()
					runCh = ch
					runLen = 1
				}
			}
			flushRun()
		}
		if band < bands-1 {
			out.WriteByte('-') // graphics LF (next 6-pixel band)
		}
	}
	out.WriteString("\x1b\\")
	return out.String()
}

// RenderMathPNG renders display LaTeX to a cached PNG via custom command, typst, or pdflatex/tectonic.
func RenderMathPNG(expr string, dark bool, customCmd string) ([]byte, int, int, error) {
	kind, _ := DetectMathRenderer(customCmd)
	if kind == "" {
		return nil, 0, 0, errors.New("no local math image renderer installed (typst or pdflatex+magick/pdftoppm)")
	}
	cacheDir := filepath.Join(platform.FreehandHome(), "cache", "math")
	_ = os.MkdirAll(cacheDir, 0o700)
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%v|%s|%s", expr, dark, kind, customCmd)))
	cachePath := filepath.Join(cacheDir, hex.EncodeToString(h[:16])+".png")
	if cached, err := os.ReadFile(cachePath); err == nil && len(cached) > 8 {
		if cfg, err := png.DecodeConfig(bytes.NewReader(cached)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return cached, cfg.Width, cfg.Height, nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	var pngBytes []byte
	var err error
	switch {
	case kind == "custom":
		pngBytes, err = runCustomMathRenderer(ctx, customCmd, expr, dark)
	case kind == "typst":
		pngBytes, err = runTypstMathRenderer(ctx, expr, dark)
	default:
		pngBytes, err = runLaTeXMathRenderer(ctx, kind, expr, dark)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, 0, errors.New("renderer did not produce a valid PNG")
	}
	_ = platform.AtomicWriteFile(cachePath, pngBytes, 0o600)
	return pngBytes, cfg.Width, cfg.Height, nil
}

func runCustomMathRenderer(ctx context.Context, customCmd, expr string, dark bool) ([]byte, error) {
	sp, _ := platform.ResolveShell("auto")
	argv := sp.CommandArgs(customCmd)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(expr)
	theme := "dark"
	if !dark {
		theme = "light"
	}
	cmd.Env = append(os.Environ(), "FREEHAND_MATH_THEME="+theme)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func runTypstMathRenderer(ctx context.Context, expr string, dark bool) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "freehand-math-typst-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	fg := "#f5f5f2"
	if !dark {
		fg = "#0b0b0c"
	}
	typSrc := fmt.Sprintf("#set page(width: auto, height: auto, margin: 8pt, fill: none)\n#set text(fill: rgb(%q), size: 15pt)\n$ %s $\n", fg, expr)
	inPath := filepath.Join(tmpDir, "math.typ")
	outPath := filepath.Join(tmpDir, "math.png")
	if err := os.WriteFile(inPath, []byte(typSrc), 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "typst", "compile", "--format", "png", "--ppi", "144", inPath, outPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("typst failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return os.ReadFile(outPath)
}

func runLaTeXMathRenderer(ctx context.Context, kind, expr string, dark bool) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "freehand-math-tex-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	colorDef := `\definecolor{fgcol}{HTML}{F5F5F2}`
	if !dark {
		colorDef = `\definecolor{fgcol}{HTML}{0B0B0C}`
	}
	texSrc := fmt.Sprintf(`\documentclass[border=6pt]{standalone}
\usepackage{amsmath,amssymb,xcolor}
%s
\begin{document}
\color{fgcol}
$\displaystyle %s $
\end{document}
`, colorDef, expr)
	texPath := filepath.Join(tmpDir, "math.tex")
	if err := os.WriteFile(texPath, []byte(texSrc), 0o600); err != nil {
		return nil, err
	}

	engine := "pdflatex"
	if strings.HasPrefix(kind, "tectonic") {
		engine = "tectonic"
	}
	var compileCmd *exec.Cmd
	if engine == "tectonic" {
		compileCmd = exec.CommandContext(ctx, "tectonic", "--outdir", tmpDir, texPath)
	} else {
		compileCmd = exec.CommandContext(ctx, "pdflatex", "-interaction=nonstopmode", "-halt-on-error", "-output-directory", tmpDir, texPath)
	}
	if out, err := compileCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s failed: %v: %s", engine, err, strings.TrimSpace(string(out)))
	}

	pdfPath := filepath.Join(tmpDir, "math.pdf")
	pngPath := filepath.Join(tmpDir, "math.png")
	if strings.HasSuffix(kind, "pdftoppm") {
		c := exec.CommandContext(ctx, "pdftoppm", "-png", "-r", "160", "-singlefile", "-transp", pdfPath, filepath.Join(tmpDir, "math"))
		if out, err := c.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("pdftoppm failed: %v: %s", err, strings.TrimSpace(string(out)))
		}
	} else {
		c := exec.CommandContext(ctx, "magick", "-density", "160", pdfPath, "-background", "none", pngPath)
		if out, err := c.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("magick failed: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return os.ReadFile(pngPath)
}

// RenderDisplayMathHybrid returns (styledLines, plainUnicodeFallback). When mode allows
// graphics ("auto", "sixel", or "kitty"), a terminal protocol is available, and a renderer
// succeeds, styledLines contains the graphics escape line + spacer rows while plainUnicodeFallback
// holds clean 2D Unicode for clipboard copy and scrollback export.
func RenderDisplayMathHybrid(expr string, pal Palette, mode, customCmd string) (styled []string, plain []string) {
	unicodeLines := RenderDisplayMath(expr, pal)
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	if mode == "unicode" {
		return unicodeLines, unicodeLines
	}

	proto := mode
	if proto == "auto" {
		proto = DetectGraphicsProtocol()
	}
	if proto != "sixel" && proto != "kitty" {
		return unicodeLines, unicodeLines
	}

	pngData, _, height, err := RenderMathPNG(expr, pal.Dark, customCmd)
	if err != nil || len(pngData) == 0 {
		return unicodeLines, unicodeLines
	}
	rows := (height + 17) / 18
	if rows < 2 {
		rows = 2
	}

	var seq string
	switch proto {
	case "kitty":
		seq = EncodeKittyPNG(pngData, rows)
	case "sixel":
		img, err := png.Decode(bytes.NewReader(pngData))
		if err != nil {
			return unicodeLines, unicodeLines
		}
		seq = EncodeSixel(img)
	}
	if seq == "" {
		return unicodeLines, unicodeLines
	}

	styledOut := make([]string, 0, rows)
	styledOut = append(styledOut, seq)
	for i := 1; i < rows; i++ {
		styledOut = append(styledOut, "")
	}
	return styledOut, unicodeLines
}
