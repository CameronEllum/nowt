package tui

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

// Palette defines the full color system matching Nowt's dark and light themes.
type Palette struct {
	Name   string
	Dark   bool
	Accent string
	Text   string
	Dim    string
	Rule   string
	OK     string
	Err    string
	Warn   string
	Code   string
	Shell  string
	Str    string
	Num    string
	AddBG  string
	DelBG  string
	Add    string
	Del    string
	Band   string
	Stops  [8]string // s1..s8 sunset spectrum
}

var DarkPalette = Palette{
	Name:   "dark",
	Dark:   true,
	Accent: "#A48BFF",
	Text:   "#F5F5F2",
	Dim:    "#9C9CA1",
	Rule:   "#55555C",
	OK:     "#5CC98B",
	Err:    "#FF6B6B",
	Warn:   "#F2B84B",
	Code:   "#8FB6FF",
	Shell:  "#FF4D8D",
	Str:    "#9AD9AE",
	Num:    "#EDC27A",
	AddBG:  "#14361F",
	DelBG:  "#451A20",
	Add:    "#7EE2A8",
	Del:    "#FFA8B4",
	Band:   "#26262B",
	Stops: [8]string{
		"#FFC42E", "#FFA428", "#FF7F3F", "#FA556B",
		"#E23C97", "#B246D2", "#697CF2", "#22C3F3",
	},
}

var LightPalette = Palette{
	Name:   "light",
	Dark:   false,
	Accent: "#6B3FF2",
	Text:   "#0B0B0C",
	Dim:    "#66666B",
	Rule:   "#B4B4AE",
	OK:     "#1A7F37",
	Err:    "#CF222E",
	Warn:   "#8F5F00",
	Code:   "#2A5FD1",
	Shell:  "#D92A5E",
	Str:    "#22723F",
	Num:    "#8A5300",
	AddBG:  "#DCF3E0",
	DelBG:  "#FBE2E0",
	Add:    "#1A7F37",
	Del:    "#CF222E",
	Band:   "#E9E9E4",
	Stops: [8]string{
		"#D49400", "#DE7C00", "#E65A1A", "#DC2E54",
		"#C51D7A", "#922BB8", "#4A60DC", "#0FA3D6",
	},
}

var GritPalette = Palette{
	Name:   "grit",
	Dark:   true,
	Accent: "#E0A458",
	Text:   "#ECEAE4",
	Dim:    "#9B9992",
	Rule:   "#52514E",
	OK:     "#78C091",
	Err:    "#E56B6F",
	Warn:   "#E0A458",
	Code:   "#64B5C6",
	Shell:  "#D96B98",
	Str:    "#8EC89A",
	Num:    "#E5B976",
	AddBG:  "#183324",
	DelBG:  "#3F1D22",
	Add:    "#85D6A3",
	Del:    "#F29BA5",
	Band:   "#212224",
	Stops: [8]string{
		"#E0A458", "#DC8E4F", "#D57452", "#C95D63",
		"#B65A86", "#956BA9", "#788EBE", "#64B5C6",
	},
}

var MoorPalette = Palette{
	Name:   "moor",
	Dark:   true,
	Accent: "#B39DF3",
	Text:   "#EFEFF5",
	Dim:    "#9698A6",
	Rule:   "#4E505E",
	OK:     "#6BD19A",
	Err:    "#FF757F",
	Warn:   "#E5B567",
	Code:   "#7FB5FF",
	Shell:  "#F7768E",
	Str:    "#9ECE6A",
	Num:    "#E0AF68",
	AddBG:  "#163226",
	DelBG:  "#421D26",
	Add:    "#8BE0B0",
	Del:    "#FF9CA6",
	Band:   "#1C1D22",
	Stops: [8]string{
		"#E5B567", "#E69868", "#EA7B74", "#E2678A",
		"#C974B8", "#B39DF3", "#8AA8FC", "#7FB5FF",
	},
}

// PaletteFor returns the requested palette ("dark", "light", "grit", or "moor").
func PaletteFor(name string) Palette {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "light":
		return LightPalette
	case "grit":
		return GritPalette
	case "moor":
		return MoorPalette
	default:
		return DarkPalette
	}
}

// DetectTheme resolves "dark", "light", "grit", "moor", or "auto" (checking COLORFGBG and terminal state).
func DetectTheme(setting string) Palette {
	switch strings.ToLower(strings.TrimSpace(setting)) {
	case "light":
		return LightPalette
	case "dark":
		return DarkPalette
	case "grit":
		return GritPalette
	case "moor":
		return MoorPalette
	}
	if fgbg := os.Getenv("COLORFGBG"); fgbg != "" {
		parts := strings.Split(fgbg, ";")
		if len(parts) > 0 {
			if bg, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1])); err == nil {
				// ANSI 7 (white) and 15 (bright white) or >= 8 except 8 (dark grey)
				if bg == 7 || bg >= 15 {
					return LightPalette
				}
				return DarkPalette
			}
		}
	}
	if termTheme := strings.ToLower(os.Getenv("NOWT_THEME")); termTheme == "light" {
		return LightPalette
	}
	return DarkPalette
}

// ParseOSC11Color parses an OSC 11 background response (\x1b]11;rgb:RRRR/GGGG/BBBB\x07)
// and returns whether the background luminance corresponds to a dark terminal.
func ParseOSC11Color(resp string) (dark bool, ok bool) {
	idx := strings.Index(resp, "rgb:")
	if idx < 0 {
		return true, false
	}
	rest := resp[idx+4:]
	end := strings.IndexAny(rest, "\x07\x1b\\")
	if end >= 0 {
		rest = rest[:end]
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return true, false
	}
	var vals [3]float64
	for i, part := range parts {
		if len(part) == 0 {
			return true, false
		}
		v, err := strconv.ParseUint(part, 16, 32)
		if err != nil {
			return true, false
		}
		maxV := math.Pow(16, float64(len(part))) - 1
		if maxV <= 0 {
			maxV = 255
		}
		vals[i] = float64(v) / maxV
	}
	lum := 0.2126*vals[0] + 0.7152*vals[1] + 0.0722*vals[2]
	return lum < 0.5, true
}

// ParseDEC2031Theme parses DEC mode 2031 theme notifications (\x1b[?997;1n dark, ;2n light).
func ParseDEC2031Theme(seq string) (string, bool) {
	if strings.Contains(seq, "?997;1n") {
		return "dark", true
	}
	if strings.Contains(seq, "?997;2n") {
		return "light", true
	}
	return "", false
}

// GlamourStyle builds a custom Glamour StyleConfig matching Palette without external JSON fetch.
func GlamourStyle(p Palette) ansi.StyleConfig {
	strPtr := func(s string) *string { return &s }
	boolPtr := func(b bool) *bool { return &b }
	uintPtr := func(u uint) *uint { return &u }

	chromaTheme := "monokai"
	if !p.Dark {
		chromaTheme = "github"
	}

	return ansi.StyleConfig{
		Document: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.Text),
			},
			Margin: uintPtr(0),
		},
		BlockQuote: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color:  strPtr(p.Dim),
				Italic: boolPtr(true),
			},
			Indent:      uintPtr(1),
			IndentToken: strPtr("│ "),
		},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
		Heading: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.Accent),
				Bold:  boolPtr(true),
			},
		},
		H1: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Prefix: "",
				Color:  strPtr(p.Accent),
				Bold:   boolPtr(true),
			},
		},
		H2: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Prefix: "",
				Color:  strPtr(p.Text),
				Bold:   boolPtr(true),
			},
		},
		H3: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Prefix: "",
				Color:  strPtr(p.Code),
				Bold:   boolPtr(true),
			},
		},
		Strong: ansi.StylePrimitive{
			Bold:  boolPtr(true),
			Color: strPtr(p.Text),
		},
		Emph: ansi.StylePrimitive{
			Italic: boolPtr(true),
		},
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: boolPtr(true),
			Color:      strPtr(p.Dim),
		},
		HorizontalRule: ansi.StylePrimitive{
			Color:  strPtr(p.Rule),
			Format: "────────────────────────────────",
		},
		Item: ansi.StylePrimitive{
			BlockPrefix: "• ",
		},
		Enumeration: ansi.StylePrimitive{
			BlockPrefix: ". ",
		},
		Link: ansi.StylePrimitive{
			Color:     strPtr(p.Code),
			Underline: boolPtr(true),
		},
		LinkText: ansi.StylePrimitive{
			Color: strPtr(p.Code),
		},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color:           strPtr(p.Code),
				BackgroundColor: strPtr(p.Band),
				Prefix:          " ",
				Suffix:          " ",
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{
					Color: strPtr(p.Text),
				},
				Margin: uintPtr(1),
			},
			Theme: chromaTheme,
		},
		Table: ansi.StyleTable{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{
					Color: strPtr(p.Text),
				},
			},
			CenterSeparator: strPtr("┼"),
			ColumnSeparator: strPtr("│"),
			RowSeparator:    strPtr("─"),
		},
	}
}

// RenderMarkdown renders markdown to ANSI lines wrapped safely at width columns,
// using Unicode + 2D box-drawing LaTeX math.
func RenderMarkdown(md string, p Palette, width int) []string {
	styled, _ := RenderMarkdownWithMath(md, p, width, "unicode", "")
	return styled
}

// RenderMarkdownWithMath renders markdown with hybrid math support, returning both
// styled lines (possibly containing Sixel/Kitty graphics escapes) and plain Unicode fallback lines.
func RenderMarkdownWithMath(md string, p Palette, width int, mathMode, customRenderer string) (styled []string, plain []string) {
	if strings.TrimSpace(md) == "" {
		return nil, nil
	}
	if width < 20 {
		width = 20
	}
	cleaned, mathBlocks, mathInlines := ExtractMath(md)
	// Let glamour render block structure without wrapping; reflow's wrapper strands short
	// trailing words (e.g. "to" alone) at some widths. The post-pass below wraps each
	// line with x's Wordwrap and keeps the paragraph's own prefix.
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(GlamourStyle(p)),
		glamour.WithWordWrap(0),
	)
	if err != nil {
		w := WrapText(md, width)
		return w, w
	}
	out, err := r.Render(cleaned)
	if err != nil {
		w := WrapText(md, width)
		return w, w
	}
	out = strings.TrimRight(out, "\r\n")
	lines := strings.Split(out, "\n")
	for len(lines) > 0 && strings.TrimSpace(xansi.Strip(lines[0])) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(xansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}

	var expanded []string
	var expandedPlain []string
	for _, ln := range lines {
		plainLn := strings.TrimSpace(xansi.Strip(ln))
		if len(mathBlocks) > 0 {
			var foundExpr string
			var found bool
			if expr, ok := mathBlocks[plainLn]; ok {
				foundExpr, found = expr, true
			} else {
				for tok, expr := range mathBlocks {
					if strings.Contains(plainLn, tok) {
						foundExpr, found = expr, true
						break
					}
				}
			}
			if found {
				stLines, plLines := RenderDisplayMathHybrid(foundExpr, p, mathMode, customRenderer)
				expanded = append(expanded, stLines...)
				// Keep PlainLines aligned or padded cleanly for selection/scrollback
				for i := range stLines {
					if i < len(plLines) {
						expandedPlain = append(expandedPlain, xansi.Strip(plLines[i]))
					} else {
						expandedPlain = append(expandedPlain, "")
					}
				}
				if len(plLines) > len(stLines) {
					for i := len(stLines); i < len(plLines); i++ {
						expanded = append(expanded, "")
						expandedPlain = append(expandedPlain, xansi.Strip(plLines[i]))
					}
				}
				continue
			}
		}
		if len(mathInlines) > 0 {
			pl := xansi.Strip(ln)
			for tok, expr := range mathInlines {
				if strings.Contains(ln, tok) {
					rendered := RenderInlineMath(expr)
					ln = strings.ReplaceAll(ln, tok, StyleFG(p.Code).Render(rendered))
					pl = strings.ReplaceAll(pl, tok, rendered)
				}
			}
			expanded = append(expanded, ln)
			expandedPlain = append(expandedPlain, pl)
			continue
		}
		expanded = append(expanded, ln)
		expandedPlain = append(expandedPlain, xansi.Strip(ln))
	}

	var wrappedStyled, wrappedPlain []string
	for idx, ln := range expanded {
		pl := ""
		if idx < len(expandedPlain) {
			pl = expandedPlain[idx]
		}
		lnW := xansi.StringWidth(ln)
		if IsGraphicsLine(ln) || lnW <= width {
			wrappedStyled = append(wrappedStyled, ln)
			wrappedPlain = append(wrappedPlain, pl)
			continue
		}
		// Keep block prefixes (list bullets, ordered markers, quote bars) on the first
		// row and indent continuation rows by the same width instead of wrapping them
		// into the text and stranding words.
		prefixW := wrapPrefixWidth(xansi.Strip(ln))
		if prefixW > 0 && width-prefixW >= 8 {
			head := xansi.Cut(ln, 0, prefixW)
			body := xansi.Cut(ln, prefixW, lnW)
			hw := xansi.Hardwrap(xansi.Wordwrap(body, width-prefixW, ""), width-prefixW, false)
			parts := strings.Split(strings.TrimRight(hw, "\r\n"), "\n")
			indent := strings.Repeat(" ", prefixW)
			for i, pt := range parts {
				row := indent + pt
				if i == 0 {
					row = head + pt
				}
				wrappedStyled = append(wrappedStyled, row)
				wrappedPlain = append(wrappedPlain, xansi.Strip(row))
			}
			continue
		}
		hw := xansi.Hardwrap(xansi.Wordwrap(ln, width, ""), width, false)
		parts := strings.Split(strings.TrimRight(hw, "\r\n"), "\n")
		for _, pt := range parts {
			wrappedStyled = append(wrappedStyled, pt)
			wrappedPlain = append(wrappedPlain, xansi.Strip(pt))
		}
	}
	return wrappedStyled, wrappedPlain
}

// wrapPrefixWidth returns the visible width of a leading markdown list/quote marker
// on an already-rendered line: leading spaces plus "• ", "│ ", or "N. " / "N) ".
func wrapPrefixWidth(plain string) int {
	trimmed := strings.TrimLeft(plain, " ")
	lead := len([]rune(plain)) - len([]rune(trimmed))
	for _, marker := range []string{"• ", "│ ", "▌ "} {
		if strings.HasPrefix(trimmed, marker) {
			return lead + xansi.StringWidth(marker)
		}
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && trimmed[i+1] == ' ' {
		return lead + i + 2
	}
	return 0
}

// WrapText wraps text on word boundaries respecting ANSI sequences and CJK/emoji widths,
// hard-wrapping any single token wider than width.
func WrapText(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	for _, raw := range rawLines {
		if raw == "" {
			out = append(out, "")
			continue
		}
		if uniseg.StringWidth(xansi.Strip(raw)) <= width {
			out = append(out, raw)
			continue
		}
		ww := xansi.Wordwrap(raw, width, "")
		for _, seg := range strings.Split(ww, "\n") {
			if uniseg.StringWidth(xansi.Strip(seg)) <= width {
				out = append(out, seg)
				continue
			}
			hw := xansi.Hardwrap(seg, width, false)
			out = append(out, strings.Split(hw, "\n")...)
		}
	}
	return out
}

// Style helpers bound to a Palette.
func StyleFG(hex string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
}

func StyleFGBold(hex string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Bold(true)
}

func PadRightANSI(s string, width int) string {
	w := xansi.StringWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	secs := int(d.Round(time.Second).Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	m := secs / 60
	s := secs % 60
	if m < 60 {
		if s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	h := m / 60
	m = m % 60
	return fmt.Sprintf("%dh%02dm", h, m)
}
