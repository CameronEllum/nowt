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

// Palette defines the full color system matching Freehand's dark and light themes.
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

// PaletteFor returns the requested palette ("dark" or "light").
func PaletteFor(name string) Palette {
	if strings.EqualFold(strings.TrimSpace(name), "light") {
		return LightPalette
	}
	return DarkPalette
}

// DetectTheme resolves "dark", "light", or "auto" (checking COLORFGBG and terminal state).
func DetectTheme(setting string) Palette {
	switch strings.ToLower(strings.TrimSpace(setting)) {
	case "light":
		return LightPalette
	case "dark":
		return DarkPalette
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
	if termTheme := strings.ToLower(os.Getenv("FREEHAND_THEME")); termTheme == "light" {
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

// RenderMarkdown renders markdown to ANSI lines wrapped safely at width columns.
func RenderMarkdown(md string, p Palette, width int) []string {
	if strings.TrimSpace(md) == "" {
		return nil
	}
	if width < 20 {
		width = 20
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(GlamourStyle(p)),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return WrapText(md, width)
	}
	out, err := r.Render(md)
	if err != nil {
		return WrapText(md, width)
	}
	out = strings.TrimRight(out, "\r\n")
	lines := strings.Split(out, "\n")
	for len(lines) > 0 && strings.TrimSpace(xansi.Strip(lines[0])) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(xansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// WrapText wraps plain text on grapheme cluster boundaries respecting CJK/emoji widths.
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
		if uniseg.StringWidth(raw) <= width {
			out = append(out, raw)
			continue
		}
		var cur strings.Builder
		curW := 0
		gr := uniseg.NewGraphemes(raw)
		for gr.Next() {
			cluster := gr.Str()
			cw := uniseg.StringWidth(cluster)
			if curW+cw > width && curW > 0 {
				out = append(out, cur.String())
				cur.Reset()
				curW = 0
			}
			cur.WriteString(cluster)
			curW += cw
		}
		out = append(out, cur.String())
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
