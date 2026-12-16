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

		case "mathrm", "mathbf", "mathit", "mathsf", "mathtt", "mathcal", "mathfrak", "mathscr", "boldsymbol", "bm", "pmb":
			raw := p.readGroupRaw()
			return p.parseSub(raw), false, kindOperand, true

		case "operatorname":
			raw := p.readGroupRaw()
			return newMathTextBox(strings.TrimSpace(raw)), false, kindFunc, true

		case "hat", "widehat", "bar", "overline", "vec", "tilde", "widetilde", "dot", "ddot", "dddot":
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
			}[cmd]
			if uniseg.GraphemeClusterCount(inner) == 1 {
				return newMathTextBox(inner + comb), false, kindOperand, true
			}
			return newMathTextBox(cmd + "(" + inner + ")"), false, kindOperand, true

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
