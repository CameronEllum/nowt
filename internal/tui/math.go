package tui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

// mathBox represents a 2D block of Unicode terminal cells with a horizontal baseline row.
type mathBox struct {
	lines    []string
	baseline int
	width    int
}

func newMathTextBox(s string) mathBox {
	return mathBox{
		lines:    []string{s},
		baseline: 0,
		width:    uniseg.StringWidth(s),
	}
}

func hConcatMathBoxes(boxes []mathBox) mathBox {
	if len(boxes) == 0 {
		return newMathTextBox("")
	}
	maxAbove := 0
	maxBelow := 0
	for _, b := range boxes {
		if len(b.lines) == 0 {
			continue
		}
		if b.baseline > maxAbove {
			maxAbove = b.baseline
		}
		below := len(b.lines) - 1 - b.baseline
		if below > maxBelow {
			maxBelow = below
		}
	}
	totalRows := maxAbove + 1 + maxBelow
	rows := make([]strings.Builder, totalRows)
	totalW := 0
	for _, b := range boxes {
		topPad := maxAbove - b.baseline
		for r := 0; r < totalRows; r++ {
			bi := r - topPad
			var seg string
			if bi >= 0 && bi < len(b.lines) {
				seg = b.lines[bi]
			}
			rows[r].WriteString(seg)
			sw := uniseg.StringWidth(seg)
			if sw < b.width {
				rows[r].WriteString(strings.Repeat(" ", b.width-sw))
			}
		}
		totalW += b.width
	}
	out := make([]string, totalRows)
	for i := range rows {
		out[i] = rows[i].String()
	}
	return mathBox{lines: out, baseline: maxAbove, width: totalW}
}

func vStackCentered(parts []mathBox, baselineIdx int) mathBox {
	maxW := 0
	for _, p := range parts {
		if p.width > maxW {
			maxW = p.width
		}
	}
	var lines []string
	baseRow := 0
	for i, p := range parts {
		if i == baselineIdx {
			baseRow = len(lines) + p.baseline
		}
		leftPad := (maxW - p.width) / 2
		for _, ln := range p.lines {
			lw := uniseg.StringWidth(ln)
			rightPad := maxW - leftPad - lw
			if rightPad < 0 {
				rightPad = 0
			}
			lines = append(lines, strings.Repeat(" ", leftPad)+ln+strings.Repeat(" ", rightPad))
		}
	}
	return mathBox{lines: lines, baseline: baseRow, width: maxW}
}

func fractionBox(num, den mathBox) mathBox {
	w := num.width
	if den.width > w {
		w = den.width
	}
	barW := w + 2
	bar := newMathTextBox(strings.Repeat("─", barW))
	return vStackCentered([]mathBox{num, bar, den}, 1)
}

func sqrtBox(inner mathBox) mathBox {
	if len(inner.lines) <= 1 {
		txt := ""
		if len(inner.lines) == 1 {
			txt = inner.lines[0]
		}
		if uniseg.StringWidth(txt) <= 1 {
			return newMathTextBox("√" + txt)
		}
		return newMathTextBox("√(" + txt + ")")
	}
	topBar := " ┌" + strings.Repeat("─", inner.width)
	out := make([]string, 0, len(inner.lines)+1)
	out = append(out, topBar)
	for i, ln := range inner.lines {
		prefix := " │"
		if i == len(inner.lines)-1 {
			prefix = "╲│"
		}
		lw := uniseg.StringWidth(ln)
		pad := inner.width - lw
		if pad < 0 {
			pad = 0
		}
		out = append(out, prefix+ln+strings.Repeat(" ", pad))
	}
	return mathBox{lines: out, baseline: inner.baseline + 1, width: inner.width + 2}
}

func bracketBox(inner mathBox, leftCh, rightCh string) mathBox {
	if len(inner.lines) <= 1 {
		return hConcatMathBoxes([]mathBox{newMathTextBox(leftCh), inner, newMathTextBox(rightCh)})
	}
	n := len(inner.lines)
	wrapCol := func(ch string) mathBox {
		rows := make([]string, n)
		for i := 0; i < n; i++ {
			switch ch {
			case "(":
				if i == 0 {
					rows[i] = "⎛"
				} else if i == n-1 {
					rows[i] = "⎝"
				} else {
					rows[i] = "⎜"
				}
			case ")":
				if i == 0 {
					rows[i] = "⎞"
				} else if i == n-1 {
					rows[i] = "⎠"
				} else {
					rows[i] = "⎟"
				}
			case "[":
				if i == 0 {
					rows[i] = "⎡"
				} else if i == n-1 {
					rows[i] = "⎣"
				} else {
					rows[i] = "⎢"
				}
			case "]":
				if i == 0 {
					rows[i] = "⎤"
				} else if i == n-1 {
					rows[i] = "⎦"
				} else {
					rows[i] = "⎥"
				}
			case "{":
				if i == 0 {
					rows[i] = "⎧"
				} else if i == n-1 {
					rows[i] = "⎩"
				} else if i == n/2 {
					rows[i] = "⎨"
				} else {
					rows[i] = "⎪"
				}
			case "}":
				if i == 0 {
					rows[i] = "⎫"
				} else if i == n-1 {
					rows[i] = "⎭"
				} else if i == n/2 {
					rows[i] = "⎬"
				} else {
					rows[i] = "⎪"
				}
			case "|":
				rows[i] = "│"
			default:
				rows[i] = ch
			}
		}
		return mathBox{lines: rows, baseline: inner.baseline, width: 1}
	}
	var parts []mathBox
	if leftCh != "" && leftCh != "." {
		parts = append(parts, wrapCol(leftCh))
	}
	parts = append(parts, inner)
	if rightCh != "" && rightCh != "." {
		parts = append(parts, wrapCol(rightCh))
	}
	return hConcatMathBoxes(parts)
}

func bigOpBox(sym string, sub, sup *mathBox) mathBox {
	core := newMathTextBox(sym)
	switch sym {
	case "∑":
		core = mathBox{lines: []string{"───", "╲  ", "╱  ", "───"}, baseline: 1, width: 3}
	case "∏":
		core = mathBox{lines: []string{"───", "│ │", "│ │"}, baseline: 1, width: 3}
	case "∫":
		core = mathBox{lines: []string{"╭", "│", "╯"}, baseline: 1, width: 1}
	}
	var stack []mathBox
	baseIdx := 0
	if sup != nil {
		stack = append(stack, *sup)
		baseIdx++
	}
	stack = append(stack, core)
	if sub != nil {
		stack = append(stack, *sub)
	}
	return vStackCentered(stack, baseIdx)
}

var latexSymbols = map[string]string{
	// Greek lowercase
	"alpha": "α", "beta": "β", "gamma": "γ", "delta": "δ", "epsilon": "ε",
	"varepsilon": "ε", "zeta": "ζ", "eta": "η", "theta": "θ", "vartheta": "ϑ",
	"iota": "ι", "kappa": "κ", "lambda": "λ", "mu": "μ", "nu": "ν",
	"xi": "ξ", "pi": "π", "varpi": "ϖ", "rho": "ρ", "varrho": "ϱ",
	"sigma": "σ", "varsigma": "ς", "tau": "τ", "upsilon": "υ", "phi": "φ",
	"varphi": "ϕ", "chi": "χ", "psi": "ψ", "omega": "ω",
	// Greek uppercase
	"Gamma": "Γ", "Delta": "Δ", "Theta": "Θ", "Lambda": "Λ", "Xi": "Ξ",
	"Pi": "Π", "Sigma": "Σ", "Upsilon": "Υ", "Phi": "Φ", "Psi": "Ψ", "Omega": "Ω",
	// Relations & operators
	"pm": "±", "mp": "∓", "times": "×", "div": "÷", "cdot": "·", "ast": "*",
	"star": "⋆", "circ": "∘", "bullet": "•", "oplus": "⊕", "otimes": "⊗",
	"leq": "≤", "le": "≤", "geq": "≥", "ge": "≥", "neq": "≠", "ne": "≠",
	"approx": "≈", "equiv": "≡", "cong": "≅", "sim": "∼", "simeq": "≃",
	"propto": "∝", "ll": "≪", "gg": "≫", "prec": "≺", "succ": "≻",
	// Set theory & logic
	"in": "∈", "notin": "∉", "ni": "∋", "subset": "⊂", "supset": "⊃",
	"subseteq": "⊆", "supseteq": "⊇", "cup": "∪", "cap": "∩",
	"emptyset": "∅", "varnothing": "∅", "forall": "∀", "exists": "∃",
	"nexists": "∄", "neg": "¬", "lnot": "¬", "land": "∧", "lor": "∨",
	"wedge": "∧", "vee": "∨", "vdash": "⊢", "models": "⊨", "bot": "⊥", "top": "⊤",
	// Long & standard arrows
	"to": "→", "rightarrow": "→", "longrightarrow": "⟶", "leftarrow": "←", "longleftarrow": "⟵", "gets": "←",
	"leftrightarrow": "↔", "longleftrightarrow": "⟷",
	"Rightarrow": "⇒", "Longrightarrow": "⟹", "Leftarrow": "⇐", "Longleftarrow": "⟸",
	"Leftrightarrow": "⇔", "Longleftrightarrow": "⟺", "iff": "⇔", "implies": "⇒", "mapsto": "↦",
	"uparrow": "↑", "downarrow": "↓",
	// Calculus & miscellaneous
	"infty": "∞", "partial": "∂", "nabla": "∇", "ell": "ℓ", "hbar": "ℏ",
	"aleph": "ℵ", "wp": "℘", "Re": "ℜ", "Im": "ℑ",
	"sum": "∑", "prod": "∏", "coprod": "∐", "int": "∫", "iint": "∬", "iiint": "∭", "oint": "∮",
	"bigcup": "⋃", "bigcap": "⋂", "bigoplus": "⨁", "bigotimes": "⨂",
	"angle": "∠", "triangle": "△", "degree": "°", "prime": "′",
	"dots": "…", "ldots": "…", "cdots": "⋯", "vdots": "⋮", "ddots": "⋱",
	"langle": "⟨", "rangle": "⟩", "lceil": "⌈", "rceil": "⌉", "lfloor": "⌊", "rfloor": "⌋",
	"mid": "∣", "parallel": "∥", "quad": "  ", "qquad": "    ", ",": " ", ";": " ", ":": " ", "!": "",
	" ": " ", "{": "{", "}": "}", "%": "%", "&": "&", "$": "$", "#": "#", "_": "_",
}

var blackboardChars = map[rune]rune{
	'C': 'ℂ', 'H': 'ℍ', 'N': 'ℕ', 'P': 'ℙ', 'Q': 'ℚ', 'R': 'ℝ', 'Z': 'ℤ',
}

// boldAlnum maps a base character to its Mathematical Alphanumeric bold and bold-italic forms,
// {upright, italic}. A terminal has no style channel inside a 2D math box, so \mathbf and
// \boldsymbol are carried by the codepoints themselves; runes without a bold form pass through.
var boldAlnum = map[rune][2]rune{
	0x0030: {0x1D7CE, 0x1D7CE},
	0x0031: {0x1D7CF, 0x1D7CF},
	0x0032: {0x1D7D0, 0x1D7D0},
	0x0033: {0x1D7D1, 0x1D7D1},
	0x0034: {0x1D7D2, 0x1D7D2},
	0x0035: {0x1D7D3, 0x1D7D3},
	0x0036: {0x1D7D4, 0x1D7D4},
	0x0037: {0x1D7D5, 0x1D7D5},
	0x0038: {0x1D7D6, 0x1D7D6},
	0x0039: {0x1D7D7, 0x1D7D7},
	0x0041: {0x1D400, 0x1D468},
	0x0042: {0x1D401, 0x1D469},
	0x0043: {0x1D402, 0x1D46A},
	0x0044: {0x1D403, 0x1D46B},
	0x0045: {0x1D404, 0x1D46C},
	0x0046: {0x1D405, 0x1D46D},
	0x0047: {0x1D406, 0x1D46E},
	0x0048: {0x1D407, 0x1D46F},
	0x0049: {0x1D408, 0x1D470},
	0x004A: {0x1D409, 0x1D471},
	0x004B: {0x1D40A, 0x1D472},
	0x004C: {0x1D40B, 0x1D473},
	0x004D: {0x1D40C, 0x1D474},
	0x004E: {0x1D40D, 0x1D475},
	0x004F: {0x1D40E, 0x1D476},
	0x0050: {0x1D40F, 0x1D477},
	0x0051: {0x1D410, 0x1D478},
	0x0052: {0x1D411, 0x1D479},
	0x0053: {0x1D412, 0x1D47A},
	0x0054: {0x1D413, 0x1D47B},
	0x0055: {0x1D414, 0x1D47C},
	0x0056: {0x1D415, 0x1D47D},
	0x0057: {0x1D416, 0x1D47E},
	0x0058: {0x1D417, 0x1D47F},
	0x0059: {0x1D418, 0x1D480},
	0x005A: {0x1D419, 0x1D481},
	0x0061: {0x1D41A, 0x1D482},
	0x0062: {0x1D41B, 0x1D483},
	0x0063: {0x1D41C, 0x1D484},
	0x0064: {0x1D41D, 0x1D485},
	0x0065: {0x1D41E, 0x1D486},
	0x0066: {0x1D41F, 0x1D487},
	0x0067: {0x1D420, 0x1D488},
	0x0068: {0x1D421, 0x1D489},
	0x0069: {0x1D422, 0x1D48A},
	0x006A: {0x1D423, 0x1D48B},
	0x006B: {0x1D424, 0x1D48C},
	0x006C: {0x1D425, 0x1D48D},
	0x006D: {0x1D426, 0x1D48E},
	0x006E: {0x1D427, 0x1D48F},
	0x006F: {0x1D428, 0x1D490},
	0x0070: {0x1D429, 0x1D491},
	0x0071: {0x1D42A, 0x1D492},
	0x0072: {0x1D42B, 0x1D493},
	0x0073: {0x1D42C, 0x1D494},
	0x0074: {0x1D42D, 0x1D495},
	0x0075: {0x1D42E, 0x1D496},
	0x0076: {0x1D42F, 0x1D497},
	0x0077: {0x1D430, 0x1D498},
	0x0078: {0x1D431, 0x1D499},
	0x0079: {0x1D432, 0x1D49A},
	0x007A: {0x1D433, 0x1D49B},
	0x0393: {0x1D6AA, 0x1D71E},
	0x0394: {0x1D6AB, 0x1D71F},
	0x0398: {0x1D6AF, 0x1D723},
	0x039B: {0x1D6B2, 0x1D726},
	0x039E: {0x1D6B5, 0x1D729},
	0x03A0: {0x1D6B7, 0x1D72B},
	0x03A3: {0x1D6BA, 0x1D72E},
	0x03A5: {0x1D6BC, 0x1D730},
	0x03A6: {0x1D6BD, 0x1D731},
	0x03A8: {0x1D6BF, 0x1D733},
	0x03A9: {0x1D6C0, 0x1D734},
	0x03B1: {0x1D6C2, 0x1D736},
	0x03B2: {0x1D6C3, 0x1D737},
	0x03B3: {0x1D6C4, 0x1D738},
	0x03B4: {0x1D6C5, 0x1D739},
	0x03B5: {0x1D6C6, 0x1D73A},
	0x03B6: {0x1D6C7, 0x1D73B},
	0x03B7: {0x1D6C8, 0x1D73C},
	0x03B8: {0x1D6C9, 0x1D73D},
	0x03B9: {0x1D6CA, 0x1D73E},
	0x03BA: {0x1D6CB, 0x1D73F},
	0x03BB: {0x1D6CC, 0x1D740},
	0x03BC: {0x1D6CD, 0x1D741},
	0x03BD: {0x1D6CE, 0x1D742},
	0x03BE: {0x1D6CF, 0x1D743},
	0x03C0: {0x1D6D1, 0x1D745},
	0x03C1: {0x1D6D2, 0x1D746},
	0x03C2: {0x1D6D3, 0x1D747},
	0x03C3: {0x1D6D4, 0x1D748},
	0x03C4: {0x1D6D5, 0x1D749},
	0x03C5: {0x1D6D6, 0x1D74A},
	0x03C6: {0x1D6D7, 0x1D74B},
	0x03C7: {0x1D6D8, 0x1D74C},
	0x03C8: {0x1D6D9, 0x1D74D},
	0x03C9: {0x1D6DA, 0x1D74E},
	0x03D1: {0x1D6DD, 0x1D751},
	0x03D5: {0x1D6DF, 0x1D753},
	0x03D6: {0x1D6E1, 0x1D755},
	0x03F1: {0x1D6E0, 0x1D754},
	0x2202: {0x1D6DB, 0x1D74F},
	0x2207: {0x1D6C1, 0x1D735},
}

// boldMathStyle rewrites the styled letters of an already rendered expression. Combining marks
// and layout runes are left alone, so an accented bold letter keeps its accent.
func boldMathStyle(inner string, italic bool) string {
	idx := 0
	if italic {
		idx = 1
	}
	var b strings.Builder
	b.Grow(len(inner) * 2)
	for _, r := range inner {
		if forms, ok := boldAlnum[r]; ok {
			r = forms[idx]
		}
		b.WriteRune(r)
	}
	return b.String()
}

var relationSymbols = map[string]bool{
	"=": true, "<": true, ">": true,
	"≤": true, "≥": true, "≠": true, "≈": true, "≡": true, "≅": true, "∼": true, "≃": true,
	"∝": true, "≪": true, "≫": true, "≺": true, "≻": true,
	"∈": true, "∉": true, "∋": true, "⊂": true, "⊃": true, "⊆": true, "⊇": true,
	"→": true, "⟶": true, "←": true, "⟵": true, "↔": true, "⟷": true,
	"⇒": true, "⟹": true, "⇐": true, "⟸": true, "⇔": true, "⟺": true, "↦": true,
	"⊢": true, "⊨": true,
}

var namedFuncs = map[string]string{
	"sin": "sin", "cos": "cos", "tan": "tan", "sec": "sec", "csc": "csc", "cot": "cot",
	"arcsin": "arcsin", "arccos": "arccos", "arctan": "arctan",
	"sinh": "sinh", "cosh": "cosh", "tanh": "tanh",
	"sinc": "sinc",
	"log": "log", "ln": "ln", "exp": "exp", "lim": "lim", "limsup": "lim sup", "liminf": "lim inf",
	"sup": "sup", "inf": "inf", "min": "min", "max": "max", "argmin": "arg min", "argmax": "arg max",
	"det": "det", "dim": "dim", "ker": "ker", "deg": "deg", "gcd": "gcd", "mod": "mod", "Pr": "Pr",
}

var supMap = map[rune]rune{
	'0': '⁰', '1': '¹', '2': '²', '3': '³', '4': '⁴', '5': '⁵', '6': '⁶', '7': '⁷', '8': '⁸', '9': '⁹',
	'+': '⁺', '-': '⁻', '=': '⁼', '(': '⁽', ')': '⁾',
	'a': 'ᵃ', 'b': 'ᵇ', 'c': 'ᶜ', 'd': 'ᵈ', 'e': 'ᵉ', 'f': 'ᶠ', 'g': 'ᵍ', 'h': 'ʰ', 'i': 'ⁱ',
	'j': 'ʲ', 'k': 'ᵏ', 'l': 'ˡ', 'm': 'ᵐ', 'n': 'ⁿ', 'o': 'ᵒ', 'p': 'ᵖ', 'r': 'ʳ', 's': 'ˢ',
	't': 'ᵗ', 'u': 'ᵘ', 'v': 'ᵛ', 'w': 'ʷ', 'x': 'ˣ', 'y': 'ʸ', 'z': 'ᶻ',
	'A': 'ᴬ', 'B': 'ᴮ', 'D': 'ᴰ', 'E': 'ᴱ', 'G': 'ᴳ', 'H': 'ᴴ', 'I': 'ᴵ', 'J': 'ᴶ',
	'K': 'ᴷ', 'L': 'ᴸ', 'M': 'ᴹ', 'N': 'ᴺ', 'O': 'ᴼ', 'P': 'ᴾ', 'R': 'ᴿ', 'T': 'ᵀ',
	'U': 'ᵁ', 'V': 'ⱽ', 'W': 'ᵂ',
}

var subMap = map[rune]rune{
	'0': '₀', '1': '₁', '2': '₂', '3': '₃', '4': '₄', '5': '₅', '6': '₆', '7': '₇', '8': '₈', '9': '₉',
	'+': '₊', '-': '₋', '=': '₌', '(': '₍', ')': '₎',
	'a': 'ₐ', 'e': 'ₑ', 'h': 'ₕ', 'i': 'ᵢ', 'j': 'ⱼ', 'k': 'ₖ', 'l': 'ₗ', 'm': 'ₘ',
	'n': 'ₙ', 'o': 'ₒ', 'p': 'ₚ', 'r': 'ᵣ', 's': 'ₛ', 't': 'ₜ', 'u': 'ᵤ', 'v': 'ᵥ', 'x': 'ₓ',
}

func toUnicodeScript(s string, m map[rune]rune) (string, bool) {
	if s == "" {
		return "", false
	}
	var b strings.Builder
	for _, r := range s {
		if r == ' ' {
			continue
		}
		mapped, ok := m[r]
		if !ok {
			return "", false
		}
		b.WriteRune(mapped)
	}
	return b.String(), b.Len() > 0
}

type texParser struct {
	src     string
	pos     int
	display bool
}

func (p *texParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *texParser) skipSpace() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
}

func (p *texParser) peek() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *texParser) readCmd() string {
	if p.pos >= len(p.src) || p.src[p.pos] != '\\' {
		return ""
	}
	p.pos++
	if p.pos >= len(p.src) {
		return ""
	}
	start := p.pos
	ch := p.src[p.pos]
	if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
		p.pos++
		return p.src[start:p.pos]
	}
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *texParser) readGroupRaw() string {
	p.skipSpace()
	if p.eof() {
		return ""
	}
	if p.peek() == '{' {
		p.pos++
		start := p.pos
		depth := 1
		for p.pos < len(p.src) && depth > 0 {
			switch p.src[p.pos] {
			case '\\':
				p.pos += 2
				continue
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					out := p.src[start:p.pos]
					p.pos++
					return out
				}
			}
			p.pos++
		}
		return p.src[start:]
	}
	if p.peek() == '\\' {
		start := p.pos
		_ = p.readCmd()
		return p.src[start:p.pos]
	}
	out := p.src[p.pos : p.pos+1]
	p.pos++
	return out
}

func (p *texParser) parseSub(raw string) mathBox {
	sub := &texParser{src: raw, display: p.display}
	return sub.parseSeq("")
}

type atomKind int

const (
	kindNone atomKind = iota
	kindOperand
	kindOpen
	kindOp
	kindRel
	kindFunc
	kindSep
)

func (p *texParser) parseSeq(stopAt string) mathBox {
	var boxes []mathBox
	prev := kindNone
	for !p.eof() {
		if stopAt != "" && strings.HasPrefix(p.src[p.pos:], stopAt) {
			break
		}
		ch := p.src[p.pos]
		if ch == '}' {
			p.pos++
			break
		}
		if unicode.IsSpace(rune(ch)) {
			p.skipSpace()
			continue
		}
		atom, isBig, kind, handled := p.parseAtom(prev)
		if !handled {
			continue
		}
		// Attach subscripts and superscripts
		var subRaw, supRaw string
		hasSub, hasSup := false, false
		for !p.eof() {
			p.skipSpace()
			if p.eof() {
				break
			}
			nx := p.peek()
			if nx == '_' && !hasSub {
				p.pos++
				subRaw = p.readGroupRaw()
				hasSub = true
				continue
			}
			if nx == '^' && !hasSup {
				p.pos++
				supRaw = p.readGroupRaw()
				hasSup = true
				continue
			}
			break
		}
		if isBig && p.display && (hasSub || hasSup) {
			var subB, supB *mathBox
			if hasSub {
				b := p.parseSub(subRaw)
				subB = &b
			}
			if hasSup {
				b := p.parseSub(supRaw)
				supB = &b
			}
			sym := "∑"
			if len(atom.lines) == 1 {
				sym = atom.lines[0]
			}
			atom = bigOpBox(sym, subB, supB)
		} else {
			if hasSub {
				s := RenderInlineMath(subRaw)
				if uni, ok := toUnicodeScript(s, subMap); ok {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox(uni)})
				} else if uniseg.StringWidth(s) <= 1 {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox("_" + s)})
				} else {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox("_(" + s + ")")})
				}
			}
			if hasSup {
				s := RenderInlineMath(supRaw)
				if uni, ok := toUnicodeScript(s, supMap); ok {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox(uni)})
				} else if uniseg.StringWidth(s) <= 1 {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox("^" + s)})
				} else {
					atom = hConcatMathBoxes([]mathBox{atom, newMathTextBox("^(" + s + ")")})
				}
			}
		}

		// Spacing between previous element and current atom
		if prev == kindFunc && kind == kindOperand && !isOpenLike(atom) {
			boxes = append(boxes, newMathTextBox(" "))
		} else if kind == kindFunc && (prev == kindOperand || prev == kindFunc) {
			boxes = append(boxes, newMathTextBox(" "))
		} else if kind == kindOperand && len(boxes) > 0 && strings.HasSuffix(lastLineOf(boxes[len(boxes)-1]), "]") && strings.HasPrefix(firstLineOf(atom), "[") {
			// Subtle gap between adjacent bracket matrices
			boxes = append(boxes, newMathTextBox(" "))
		}

		boxes = append(boxes, atom)
		prev = kind
	}
	return hConcatMathBoxes(boxes)
}

func isOpenLike(b mathBox) bool {
	if len(b.lines) == 0 {
		return false
	}
	t := strings.TrimSpace(b.lines[0])
	return strings.HasPrefix(t, "(") || strings.HasPrefix(t, "[") || strings.HasPrefix(t, "{") ||
		strings.HasPrefix(t, "⎛") || strings.HasPrefix(t, "⎡") || strings.HasPrefix(t, "⎧")
}

func firstLineOf(b mathBox) string {
	if len(b.lines) == 0 {
		return ""
	}
	return strings.TrimSpace(b.lines[0])
}

func lastLineOf(b mathBox) string {
	if len(b.lines) == 0 {
		return ""
	}
	return strings.TrimSpace(b.lines[len(b.lines)-1])
}

var ignoredCommands = map[string]bool{
	"displaystyle": true, "textstyle": true, "scriptstyle": true, "scriptscriptstyle": true,
	"limits": true, "nolimits": true,
	"big": true, "Big": true, "bigg": true, "Bigg": true,
	"bigl": true, "bigr": true, "Bigl": true, "Bigr": true,
	"biggl": true, "biggr": true, "Biggl": true, "Biggr": true,
	"phantom": false,
}

func (p *texParser) parseAtom(prev atomKind) (mathBox, bool, atomKind, bool) {
	if p.eof() {
		return newMathTextBox(""), false, kindNone, false
	}
	ch := p.src[p.pos]
	if ch == '{' {
		raw := p.readGroupRaw()
		return p.parseSub(raw), false, kindOperand, true
	}
	if ch == '\\' {
		cmd := p.readCmd()
		if ignoredCommands[cmd] {
			return mathBox{}, false, prev, false
		}
		if cmd == "phantom" || cmd == "hphantom" {
			_ = p.readGroupRaw()
			return mathBox{}, false, prev, false
		}
		switch cmd {
		case "frac", "dfrac", "tfrac":
			numRaw := p.readGroupRaw()
			denRaw := p.readGroupRaw()
			if !p.display {
				n := RenderInlineMath(numRaw)
				d := RenderInlineMath(denRaw)
				if strings.ContainsAny(n, "+- ") && !strings.HasPrefix(n, "(") {
					n = "(" + n + ")"
				}
				if strings.ContainsAny(d, "+- ") && !strings.HasPrefix(d, "(") {
					d = "(" + d + ")"
				}
				return newMathTextBox(n + "/" + d), false, kindOperand, true
			}
			return fractionBox(p.parseSub(numRaw), p.parseSub(denRaw)), false, kindOperand, true

		case "binom":
			nRaw := p.readGroupRaw()
			kRaw := p.readGroupRaw()
			if !p.display {
				return newMathTextBox("C(" + RenderInlineMath(nRaw) + ", " + RenderInlineMath(kRaw) + ")"), false, kindOperand, true
			}
			inner := vStackCentered([]mathBox{p.parseSub(nRaw), p.parseSub(kRaw)}, 0)
			return bracketBox(inner, "(", ")"), false, kindOperand, true

		case "sqrt":
			p.skipSpace()
			rootIdx := ""
			if p.peek() == '[' {
				p.pos++
				start := p.pos
				for !p.eof() && p.src[p.pos] != ']' {
					p.pos++
				}
				rootIdx = p.src[start:p.pos]
				if p.peek() == ']' {
					p.pos++
				}
			}
			bodyRaw := p.readGroupRaw()
			b := sqrtBox(p.parseSub(bodyRaw))
			if rootIdx != "" {
				if uni, ok := toUnicodeScript(RenderInlineMath(rootIdx), supMap); ok {
					b = hConcatMathBoxes([]mathBox{newMathTextBox(uni), b})
				} else {
					b = hConcatMathBoxes([]mathBox{newMathTextBox(rootIdx), b})
				}
			}
			return b, false, kindOperand, true

		case "mathbb":
			raw := p.readGroupRaw()
			var b strings.Builder
			for _, r := range raw {
				if mapped, ok := blackboardChars[r]; ok {
					b.WriteRune(mapped)
				} else {
					b.WriteRune(r)
				}
			}
			return newMathTextBox(b.String()), false, kindOperand, true

		case "text", "textrm":
			raw := p.readGroupRaw()
			return newMathTextBox(raw), false, kindOperand, true

		case "mathbf", "pmb":
			raw := p.readGroupRaw()
			return newMathTextBox(boldMathStyle(RenderInlineMath(raw), false)), false, kindOperand, true

		case "boldsymbol", "bm":
			raw := p.readGroupRaw()
			return newMathTextBox(boldMathStyle(RenderInlineMath(raw), true)), false, kindOperand, true

		case "mathrm", "mathit", "mathsf", "mathtt", "mathcal", "mathfrak", "mathscr":
			raw := p.readGroupRaw()
			return p.parseSub(raw), false, kindOperand, true

		case "operatorname":
			raw := p.readGroupRaw()
			return newMathTextBox(strings.TrimSpace(raw)), false, kindFunc, true

		case "hat", "widehat", "bar", "overline", "vec", "tilde", "widetilde", "dot", "ddot", "dddot", "ddddot":
			raw := p.readGroupRaw()
			inner := RenderInlineMath(raw)
			comb := map[string]string{
				"hat":       "\u0302",
				"widehat":   "\u0302",
				"bar":       "\u0304",
				"overline":  "\u0304",
				"vec":       "\u20d7",
				"tilde":     "\u0303",
				"widetilde": "\u0303",
				"dot":       "\u0307",
				"ddot":      "\u0308",
				"dddot":     "\u20db",
				"ddddot":    "\u20dc",
			}[cmd]
			// The mark rides on the first letter of the base: \ddot{x} and \ddot{AB} put it on A.
			first, rest, _, _ := uniseg.FirstGraphemeClusterInString(inner, -1)
			if first == "" {
				return newMathTextBox(cmd + "(" + inner + ")"), false, kindOperand, true
			}
			// Wide accents cannot stretch in a cell grid; over more than one letter keep the source.
			if rest != "" && (cmd == "widehat" || cmd == "widetilde") {
				return newMathTextBox(cmd + "(" + inner + ")"), false, kindOperand, true
			}
			return newMathTextBox(first + comb + rest), false, kindOperand, true

		case "left":
			p.skipSpace()
			ld := p.readDelimiter()
			body := p.parseSeq(`\right`)
			if strings.HasPrefix(p.src[p.pos:], `\right`) {
				p.pos += len(`\right`)
			}
			p.skipSpace()
			rd := p.readDelimiter()
			return bracketBox(body, ld, rd), false, kindOperand, true

		case "begin":
			env := strings.TrimSpace(p.readGroupRaw())
			stop := `\end{` + env + `}`
			start := p.pos
			idx := strings.Index(p.src[p.pos:], stop)
			var body string
			if idx >= 0 {
				body = p.src[start : start+idx]
				p.pos = start + idx + len(stop)
			} else {
				body = p.src[start:]
				p.pos = len(p.src)
			}
			return p.renderMatrixEnv(env, body), false, kindOperand, true

		case "sum", "prod", "int", "lim":
			sym := latexSymbols[cmd]
			if sym == "" {
				sym = cmd
			}
			return newMathTextBox(sym), true, kindOp, true
		}

		if fn, ok := namedFuncs[cmd]; ok {
			return newMathTextBox(fn), false, kindFunc, true
		}
		if sym, ok := latexSymbols[cmd]; ok {
			if relationSymbols[sym] {
				return newMathTextBox(" " + sym + " "), false, kindRel, true
			}
			if sym == "±" || sym == "∓" {
				if prev == kindOperand || prev == kindNone {
					if prev == kindOperand {
						return newMathTextBox(" " + sym + " "), false, kindOp, true
					}
					return newMathTextBox(sym), false, kindOp, true
				}
				return newMathTextBox(sym), false, kindOp, true
			}
			return newMathTextBox(sym), false, kindOperand, true
		}
		return newMathTextBox(cmd), false, kindOperand, true
	}

	// Plain characters & operator spacing
	p.pos++
	switch ch {
	case '+', '-':
		if prev == kindOperand {
			return newMathTextBox(" " + string(ch) + " "), false, kindOp, true
		}
		return newMathTextBox(string(ch)), false, kindOp, true
	case '=', '<', '>':
		return newMathTextBox(" " + string(ch) + " "), false, kindRel, true
	case ',':
		return newMathTextBox(", "), false, kindSep, true
	case '(', '[', '{':
		return newMathTextBox(string(ch)), false, kindOpen, true
	default:
		return newMathTextBox(string(ch)), false, kindOperand, true
	}
}

func (p *texParser) readDelimiter() string {
	if p.eof() {
		return ""
	}
	if p.peek() == '\\' {
		cmd := p.readCmd()
		if sym, ok := latexSymbols[cmd]; ok {
			return sym
		}
		return cmd
	}
	ch := p.src[p.pos : p.pos+1]
	p.pos++
	return ch
}

func (p *texParser) renderMatrixEnv(env, body string) mathBox {
	rawRows := strings.Split(body, `\\`)
	var grid [][]mathBox
	maxCols := 0
	for _, rStr := range rawRows {
		rStr = strings.TrimSpace(rStr)
		if rStr == "" {
			continue
		}
		colsStr := strings.Split(rStr, "&")
		row := make([]mathBox, len(colsStr))
		for c, cStr := range colsStr {
			if p.display {
				row[c] = p.parseSub(strings.TrimSpace(cStr))
			} else {
				row[c] = newMathTextBox(RenderInlineMath(strings.TrimSpace(cStr)))
			}
		}
		if len(row) > maxCols {
			maxCols = len(row)
		}
		grid = append(grid, row)
	}
	if len(grid) == 0 {
		return newMathTextBox("")
	}
	if !p.display {
		var rowsOut []string
		for _, r := range grid {
			var cols []string
			for _, c := range r {
				cols = append(cols, strings.Join(c.lines, " "))
			}
			rowsOut = append(rowsOut, strings.Join(cols, ", "))
		}
		return newMathTextBox("[" + strings.Join(rowsOut, "; ") + "]")
	}

	colW := make([]int, maxCols)
	for _, r := range grid {
		for c, cell := range r {
			if cell.width > colW[c] {
				colW[c] = cell.width
			}
		}
	}
	isAligned := env == "aligned" || env == "align" || env == "align*" || env == "split"
	isCases := env == "cases" || env == "gather" || env == "gather*"
	var allLines []string
	for ri, r := range grid {
		maxH := 1
		for _, cell := range r {
			if len(cell.lines) > maxH {
				maxH = len(cell.lines)
			}
		}
		for lineIdx := 0; lineIdx < maxH; lineIdx++ {
			var rowBuf strings.Builder
			for c := 0; c < maxCols; c++ {
				if c > 0 {
					if isAligned && c%2 == 1 {
						rowBuf.WriteString(" ")
					} else {
						rowBuf.WriteString("  ")
					}
				}
				var seg string
				if c < len(r) && lineIdx < len(r[c].lines) {
					seg = r[c].lines[lineIdx]
				}
				sw := uniseg.StringWidth(seg)
				var leftPad, rightPad int
				switch {
				case isCases:
					leftPad = 0
					rightPad = colW[c] - sw
				case isAligned && c%2 == 0:
					leftPad = colW[c] - sw
					rightPad = 0
				case isAligned && c%2 == 1:
					leftPad = 0
					rightPad = colW[c] - sw
				default:
					leftPad = (colW[c] - sw) / 2
					rightPad = colW[c] - leftPad - sw
				}
				if rightPad < 0 {
					rightPad = 0
				}
				rowBuf.WriteString(strings.Repeat(" ", leftPad))
				rowBuf.WriteString(seg)
				rowBuf.WriteString(strings.Repeat(" ", rightPad))
			}
			if !isAligned && !isCases {
				allLines = append(allLines, " "+rowBuf.String()+" ")
			} else {
				allLines = append(allLines, rowBuf.String())
			}
		}
		if ri < len(grid)-1 && maxH > 1 {
			allLines = append(allLines, strings.Repeat(" ", uniseg.StringWidth(allLines[len(allLines)-1])))
		}
	}
	totalW := 0
	for c, w := range colW {
		if c > 0 {
			if isAligned && c%2 == 1 {
				totalW += 1
			} else {
				totalW += 2
			}
		}
		totalW += w
	}
	if !isAligned && !isCases {
		totalW += 2
	}
	inner := mathBox{lines: allLines, baseline: len(allLines) / 2, width: totalW}
	switch env {
	case "pmatrix":
		return bracketBox(inner, "(", ")")
	case "bmatrix":
		return bracketBox(inner, "[", "]")
	case "Bmatrix":
		return bracketBox(inner, "{", "}")
	case "vmatrix":
		return bracketBox(inner, "|", "|")
	case "cases":
		return bracketBox(inner, "{", "")
	default:
		return inner
	}
}

// RenderInlineMath converts an inline LaTeX expression into compact normalized Unicode math.
func RenderInlineMath(expr string) string {
	p := &texParser{src: strings.TrimSpace(expr), display: false}
	box := p.parseSeq("")
	out := strings.Join(box.lines, " ")
	out = strings.Join(strings.Fields(out), " ")
	// Tidy spaces around parentheses and unary operators
	out = strings.ReplaceAll(out, "( ", "(")
	out = strings.ReplaceAll(out, " )", ")")
	return strings.TrimSpace(out)
}

// RenderDisplayMath converts display LaTeX into a styled 2D Unicode block.
func RenderDisplayMath(expr string, pal Palette) []string {
	p := &texParser{src: strings.TrimSpace(expr), display: true}
	box := p.parseSeq("")
	st := StyleFG(pal.Code)
	var out []string
	for _, ln := range box.lines {
		if strings.TrimSpace(ln) == "" && len(out) == 0 {
			continue
		}
		out = append(out, "  "+st.Render(strings.TrimRight(ln, " ")))
	}
	return out
}

// ExtractMath replaces $$...$$, \[...\], \(...\), and valid $...$ spans with
// alphanumeric placeholders so markdown parsing never mangles LaTeX or code blocks.
func ExtractMath(md string) (cleaned string, blocks map[string]string, inlines map[string]string) {
	blocks = map[string]string{}
	inlines = map[string]string{}
	var out strings.Builder
	bIdx, iIdx := 0, 0

	n := len(md)
	i := 0
	for i < n {
		// 1. Skip fenced code blocks (``` or ~~~) at line starts.
		if (i == 0 || md[i-1] == '\n') && (strings.HasPrefix(md[i:], "```") || strings.HasPrefix(md[i:], "~~~")) {
			fence := md[i : i+3]
			endFence := strings.Index(md[i+3:], "\n"+fence)
			if endFence >= 0 {
				closeIdx := i + 3 + endFence + 1 + 3
				for closeIdx < n && md[closeIdx] != '\n' {
					closeIdx++
				}
				out.WriteString(md[i:closeIdx])
				i = closeIdx
				continue
			}
		}

		// 2. Skip inline code spans (`...`).
		if md[i] == '`' {
			ticks := 0
			for i+ticks < n && md[i+ticks] == '`' {
				ticks++
			}
			delim := md[i : i+ticks]
			if closeRel := strings.Index(md[i+ticks:], delim); closeRel >= 0 {
				end := i + ticks + closeRel + ticks
				out.WriteString(md[i:end])
				i = end
				continue
			}
		}

		// 3. Escaped dollar \$ -> literal
		if md[i] == '\\' && i+1 < n && md[i+1] == '$' {
			out.WriteString(`\$`)
			i += 2
			continue
		}

		// 4. Display math $$...$$
		if strings.HasPrefix(md[i:], "$$") {
			if closeRel := findUnescaped(md[i+2:], "$$"); closeRel >= 0 {
				expr := md[i+2 : i+2+closeRel]
				tok := fmt.Sprintf("FHMATHBLOCK%dEND", bIdx)
				bIdx++
				blocks[tok] = expr
				out.WriteString("\n\n" + tok + "\n\n")
				i = i + 2 + closeRel + 2
				continue
			}
		}

		// 5. Display math \[...\]
		if strings.HasPrefix(md[i:], `\[`) {
			if closeRel := findUnescaped(md[i+2:], `\]`); closeRel >= 0 {
				expr := md[i+2 : i+2+closeRel]
				tok := fmt.Sprintf("FHMATHBLOCK%dEND", bIdx)
				bIdx++
				blocks[tok] = expr
				out.WriteString("\n\n" + tok + "\n\n")
				i = i + 2 + closeRel + 2
				continue
			}
		}

		// 6. Inline math \(...\)
		if strings.HasPrefix(md[i:], `\(`) {
			if closeRel := findUnescaped(md[i+2:], `\)`); closeRel >= 0 {
				expr := md[i+2 : i+2+closeRel]
				tok := fmt.Sprintf("FHMATHINLINE%dEND", iIdx)
				iIdx++
				inlines[tok] = expr
				out.WriteString(tok)
				i = i + 2 + closeRel + 2
				continue
			}
		}

		// 7. Inline math $...$ (strict currency guard: avoid $5/$25 or "$10 and $20")
		if md[i] == '$' && i+1 < n && !unicode.IsSpace(rune(md[i+1])) {
			if closeRel := findInlineDollarClose(md[i+1:]); closeRel > 0 {
				expr := md[i+1 : i+1+closeRel]
				tok := fmt.Sprintf("FHMATHINLINE%dEND", iIdx)
				iIdx++
				inlines[tok] = expr
				out.WriteString(tok)
				i = i + 1 + closeRel + 1
				continue
			}
		}

		out.WriteByte(md[i])
		i++
	}
	return out.String(), blocks, inlines
}

func findUnescaped(s, delim string) int {
	pos := 0
	for {
		idx := strings.Index(s[pos:], delim)
		if idx < 0 {
			return -1
		}
		abs := pos + idx
		if abs == 0 || s[abs-1] != '\\' {
			return abs
		}
		pos = abs + len(delim)
	}
}

func findInlineDollarClose(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return -1
		}
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '$' {
			if i == 0 || unicode.IsSpace(rune(s[i-1])) {
				return -1
			}
			// If closing $ is immediately followed by a digit (e.g. $5/$25), skip as currency
			if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				return -1
			}
			// If expression is purely currency-like numbers/words (no math chars or letters adjacent to math), check heuristic:
			expr := s[:i]
			if looksLikeCurrency(expr) {
				return -1
			}
			return i
		}
	}
	return -1
}

func looksLikeCurrency(expr string) bool {
	// Currency amounts typically look like "5/25", "10 and ", "100.50 "
	if strings.ContainsAny(expr, `\_^{}=<>+-*/|[]()`) {
		return false
	}
	if len(expr) > 0 && expr[0] >= '0' && expr[0] <= '9' && strings.Contains(expr, " ") {
		return true
	}
	return false
}
