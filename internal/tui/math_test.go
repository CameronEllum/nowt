package tui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	xansi "github.com/charmbracelet/x/ansi"
)

func TestExtractMathSafetyAndCodeBlocks(t *testing.T) {
	md := "Prices are $5/$25 or $10 and $20.\n" +
		"Inline code `$x^2$` should stay raw.\n" +
		"```tex\n$$\\frac{a}{b}$$\n```\n" +
		"Real math: $\\alpha_i^2 + \\beta \\le \\sqrt{n}$ and \\(x \\in \\mathbb{R}\\).\n\n" +
		"$$\\frac{1}{n} \\sum_{i=1}^n x_i$$\n"

	cleaned, blocks, inlines := ExtractMath(md)
	if len(blocks) != 1 || len(inlines) != 2 {
		t.Fatalf("expected 1 display block and 2 inlines, got blocks=%d inlines=%d\ncleaned:\n%s", len(blocks), len(inlines), cleaned)
	}
	if !strings.Contains(cleaned, "$5/$25") || !strings.Contains(cleaned, "$10 and $20") {
		t.Fatalf("currency text should be preserved intact:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, "`$x^2$`") || !strings.Contains(cleaned, "```tex\n$$\\frac{a}{b}$$\n```") {
		t.Fatalf("inline/fenced code blocks should not be extracted:\n%s", cleaned)
	}
}

func TestInlineAndDisplayMathRendering(t *testing.T) {
	in := RenderInlineMath(`\alpha_i^2 + \beta \le \sqrt{n} \in \mathbb{R}`)
	for _, want := range []string{"αᵢ²", "β", "≤", "√n", "∈", "ℝ"} {
		if !strings.Contains(in, want) {
			t.Fatalf("expected inline math to contain %q, got %q", want, in)
		}
	}

	fracLines := RenderDisplayMath(`\frac{\pi^2}{6}`, DarkPalette)
	joinedFrac := xansi.Strip(strings.Join(fracLines, "\n"))
	if len(fracLines) < 3 || !strings.Contains(joinedFrac, "π²") || !strings.Contains(joinedFrac, "───") || !strings.Contains(joinedFrac, "6") {
		t.Fatalf("expected 2D stacked fraction, got:\n%s", joinedFrac)
	}

	matLines := RenderDisplayMath(`\begin{bmatrix} 1 & 2 \\ 3 & 4 \end{bmatrix}`, DarkPalette)
	joinedMat := xansi.Strip(strings.Join(matLines, "\n"))
	if len(matLines) < 2 || !strings.Contains(joinedMat, "⎡") || !strings.Contains(joinedMat, "⎦") {
		t.Fatalf("expected 2D tall matrix brackets, got:\n%s", joinedMat)
	}

	mdLines := RenderMarkdown("Euler: $e^{i\\pi} + 1 = 0$\n\n$$\\sum_{k=1}^{n} \\frac{1}{k^2} = \\frac{\\pi^2}{6}$$", DarkPalette, 80)
	mdPlain := xansi.Strip(strings.Join(mdLines, "\n"))
	if !strings.Contains(mdPlain, "e^(iπ) + 1 = 0") || !strings.Contains(mdPlain, "π²") || !strings.Contains(mdPlain, "───") {
		t.Fatalf("expected integrated RenderMarkdown math output, got:\n%s", mdPlain)
	}
}

func TestHybridGraphicsEncodersAndProtocol(t *testing.T) {
	t.Setenv("KITTY_WINDOW_ID", "42")
	t.Setenv("WT_SESSION", "")
	if got := DetectGraphicsProtocol(); got != "kitty" {
		t.Fatalf("expected kitty protocol, got %q", got)
	}
	t.Setenv("KITTY_WINDOW_ID", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TERM_PROGRAM", "")
	t.Setenv("WT_SESSION", "wt-1")
	if got := DetectGraphicsProtocol(); got != "sixel" {
		t.Fatalf("expected sixel protocol for Windows Terminal, got %q", got)
	}

	// Build small in-memory PNG
	img := image.NewNRGBA(image.Rect(0, 0, 12, 12))
	for y := 2; y < 10; y++ {
		img.Set(y, y, color.NRGBA{R: 143, G: 182, B: 255, A: 255})
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	kitty := EncodeKittyPNG(pngBuf.Bytes(), 2)
	if !strings.HasPrefix(kitty, "\x1b_Ga=T,f=100,r=2,m=") || !strings.HasSuffix(kitty, "\x1b\\") || !IsGraphicsLine("  "+kitty) {
		t.Fatalf("unexpected Kitty APC encoding: %q", kitty)
	}

	sixel := EncodeSixel(img)
	if !strings.HasPrefix(sixel, "\x1bP0;1q") || !strings.HasSuffix(sixel, "\x1b\\") || !IsGraphicsLine("  "+sixel) {
		t.Fatalf("unexpected Sixel DCS encoding: %q", sixel)
	}

	// Graceful fallback to Unicode 2D box when renderer is missing
	styled, plain := RenderDisplayMathHybrid(`\frac{1}{2}`, DarkPalette, "unicode", "")
	if len(styled) < 3 || len(plain) != len(styled) || IsGraphicsLine(styled[0]) {
		t.Fatalf("expected Unicode 2D fallback, got styled=%#v", styled)
	}
	if !IsSlashBusyOK("math") {
		t.Fatalf("expected /math to be allowed while busy")
	}
}

func TestPhysicsStressMathCases(t *testing.T) {
	cases := []struct {
		expr string
		want []string
		ban  []string
	}{
		{
			// \mathbf and \boldsymbol are bold codepoints: U+1D42B bold r, U+1D73D bold italic theta.
			expr: `m\ddot{\mathbf{r}} = F(\mathbf{r}, \dot{\mathbf{r}}, t)`,
			want: []string{"m\U0001D42B\u0308", "\U0001D42B\u0307"},
			ban:  []string{"ddot", "mathbf"},
		},
		{
			expr: `\dot{\boldsymbol{\theta}}`,
			want: []string{"\U0001D73D\u0307"},
			ban:  []string{"boldsymbol"},
		},
		{
			// \bm is bold italic; \mathbf and \pmb are upright bold.
			expr: `\bm{v} + \mathbf{v} + \pmb{v}`,
			want: []string{"\U0001D497 + \U0001D42F + \U0001D42F"},
			ban:  []string{"bm", "mathbf", "pmb"},
		},
		{
			// An accent rides the first letter of a longer base instead of leaking the command name.
			expr: `\ddot{AB}`,
			want: []string{"A\u0308B"},
			ban:  []string{"ddot"},
		},
		{
			expr: `\dddot{x} + \ddddot{x}`,
			want: []string{"x\u20db", "x\u20dc"},
			ban:  []string{"dddot"},
		},
		{
			expr: `\ell\ddot{\theta} + g\sin\theta = 0`,
			want: []string{"ℓ", "θ\u0308", "g sin θ = 0"},
			ban:  []string{"ddot", "gsin"},
		},
		{
			expr: `\sin\theta \approx \theta`,
			want: []string{"sin θ ≈ θ"},
		},
		{
			expr: `\ddot{\theta} + \omega_0^2 \theta = 0 \Longrightarrow \theta(t)`,
			want: []string{"θ\u0308", "⟹"},
			ban:  []string{"Longrightarrow", "ddot"},
		},
		{
			expr: `\displaystyle\int_0^T L\, dt`,
			want: []string{"∫₀ᵀ"},
			ban:  []string{"displaystyle"},
		},
		{
			expr: `e^{-t/\tau}`,
			want: []string{"e^(-t/τ)"},
			ban:  []string{"- t"},
		},
		{
			expr: `\operatorname{sinc} x`,
			want: []string{"sinc x"},
		},
	}

	for _, tc := range cases {
		got := RenderInlineMath(tc.expr)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Fatalf("RenderInlineMath(%q) = %q; expected substring %q", tc.expr, got, w)
			}
		}
		for _, b := range tc.ban {
			if strings.Contains(got, b) {
				t.Fatalf("RenderInlineMath(%q) = %q; forbidden literal %q leaked", tc.expr, got, b)
			}
		}
	}

	// Verify aligned equations keep '=' aligned cleanly without 'ddot' leakage
	aligned := RenderDisplayMath(`\begin{aligned}(m_1+m_2)\ell_1\ddot{\theta}_1 &= 0\\ \ell_2\ddot{\theta}_2 &= 0\end{aligned}`, DarkPalette)
	alStr := xansi.Strip(strings.Join(aligned, "\n"))
	if strings.Contains(alStr, "ddot") || !strings.Contains(alStr, "= 0") {
		t.Fatalf("unexpected aligned display render:\n%s", alStr)
	}
}
