package tui

import (
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// Exact 6x9 Braille mark and stroke progress map ported from brand.py.
var (
	BrandMark = [6]string{
		"   ⢰⠋⢳",
		"   ⢸ ⡼",
		"   ⣼⠞⠁",
		"⣠⠴⠚⣇⣠⠤⠖⠒⠂",
		" ⡴⢋⡇",
		" ⢧⡼",
	}
	BrandAlong = [6]string{
		"   eca",
		"   g 7",
		"   i55",
		"123wwxyzz",
		" tvv",
		" ro",
	}
	BrandWidth  = 9
	BrandName   = "Nowt"
	BrandSlogan = "Give the model nowt but a shell!"
	brandScale  = "0123456789abcdefghijklmnopqrstuvwxyz"
)

// Meter / Slam animation constants ported from meter.py.
const (
	SlamFPS     = 30
	SlamARM     = 16
	SlamGO      = 30
	SlamHIT     = 44
	SlamEND     = 90
	SlamTRAVEL  = 10
	SlamWAIT    = 60
	SlamHOLD    = 45
	SlamTOTAL   = 2*SlamTRAVEL + SlamWAIT + SlamEND + SlamHOLD
	BreathSecs  = 2.6
	SweepSecs   = 3.0
	PulseSecs   = 1.2
	SlamRefresh = 60
	StageRows   = 4
	WhiteHex    = "#ffffff"
)

var (
	BarKinds = []string{"line", "wide", "block"}
	BarParts = []rune(" ▏▎▍▌▋▊▉█")
)

type MeterCell struct {
	Ch   string
	FG   string
	BG   string
	Bold bool
}

func (c MeterCell) Render() string {
	if c.FG == "" && c.BG == "" && !c.Bold {
		return c.Ch
	}
	st := lipgloss.NewStyle()
	if c.FG != "" {
		st = st.Foreground(lipgloss.Color(c.FG))
	}
	if c.BG != "" {
		st = st.Background(lipgloss.Color(c.BG))
	}
	if c.Bold {
		st = st.Bold(true)
	}
	return st.Render(c.Ch)
}

func RenderCells(cells []MeterCell) string {
	var b strings.Builder
	for _, c := range cells {
		b.WriteString(c.Render())
	}
	return b.String()
}

func parseHexRGB(c string) (int, int, int) {
	c = strings.TrimPrefix(strings.TrimSpace(c), "#")
	if len(c) != 6 {
		return 255, 255, 255
	}
	r, _ := strconv.ParseInt(c[0:2], 16, 64)
	g, _ := strconv.ParseInt(c[2:4], 16, 64)
	b, _ := strconv.ParseInt(c[4:6], 16, 64)
	return int(r), int(g), int(b)
}

// Blend linearly blends two #rrggbb colors in sRGB space.
func Blend(a, b string, t float64) string {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	r0, g0, b0 := parseHexRGB(a)
	r1, g1, b1 := parseHexRGB(b)
	r := int(math.Round(float64(r0) + float64(r1-r0)*t))
	g := int(math.Round(float64(g0) + float64(g1-g0)*t))
	bl := int(math.Round(float64(b0) + float64(b1-b0)*t))
	return fmt.Sprintf("#%02x%02x%02x", clampByte(r), clampByte(g), clampByte(bl))
}

func clampByte(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func toOKLCH(c string) (float64, float64, float64) {
	ri, gi, bi := parseHexRGB(c)
	lin := func(v int) float64 {
		f := float64(v) / 255.0
		if f <= 0.04045 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	r, g, b := lin(ri), lin(gi), lin(bi)
	l := math.Cbrt(0.4122214708*r + 0.5363325363*g + 0.0514459929*b)
	m := math.Cbrt(0.2119034982*r + 0.6806995451*g + 0.1073969566*b)
	s := math.Cbrt(0.0883024619*r + 0.2817188376*g + 0.6299787005*b)
	L := 0.2104542553*l + 0.7936177850*m - 0.0040720468*s
	a := 1.9779984951*l - 2.4285922050*m + 0.4505937099*s
	bb := 0.0259040371*l + 0.7827717662*m - 0.8086757660*s
	return L, math.Hypot(a, bb), math.Atan2(bb, a)
}

func oklchToHex(L, C, h float64) (string, bool) {
	a, b := C*math.Cos(h), C*math.Sin(h)
	l3 := L + 0.3963377774*a + 0.2158037573*b
	m3 := L - 0.1055613458*a - 0.0638541728*b
	s3 := L - 0.0894841775*a - 1.2914855480*b
	l, m, s := l3*l3*l3, m3*m3*m3, s3*s3*s3
	rgb := [3]float64{
		4.0767416621*l - 3.3077115913*m + 0.2309699292*s,
		-1.2684380046*l + 2.6097574011*m - 0.3413193965*s,
		-0.0041960863*l - 0.7034186147*m + 1.7076147010*s,
	}
	for _, v := range rgb {
		if v < -1e-4 || v > 1+1e-4 {
			return "", false
		}
	}
	enc := func(v float64) int {
		if v < 0 {
			v = 0
		} else if v > 1 {
			v = 1
		}
		var out float64
		if v <= 0.0031308 {
			out = 12.92 * v
		} else {
			out = 1.055*math.Pow(v, 1.0/2.4) - 0.055
		}
		return clampByte(int(math.Round(255 * out)))
	}
	return fmt.Sprintf("#%02x%02x%02x", enc(rgb[0]), enc(rgb[1]), enc(rgb[2])), true
}

// Tint moves from grey's lightness toward colour along colour's own OKLCH hue.
func Tint(grey, colour string, t, lift float64) string {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	l0, _, _ := toOKLCH(grey)
	l1, c1, h := toOKLCH(colour)
	L := l0 + (l1+lift-l0)*t
	C := c1 * t
	for C > 0 {
		if hex, ok := oklchToHex(L, C, h); ok {
			return hex
		}
		C -= 0.005
	}
	if hex, ok := oklchToHex(L, 0, h); ok {
		return hex
	}
	return Blend(grey, colour, t)
}

func Hot(p Palette) string {
	if p.Dark {
		return WhiteHex
	}
	return p.Text
}

func Ease(u float64) float64 {
	if u < 0 {
		u = 0
	} else if u > 1 {
		u = 1
	}
	return u * u * (3 - 2*u)
}

func Shimmer(n int, secs float64, p Palette) []string {
	peak := WhiteHex
	if !p.Dark {
		peak = p.Text
	}
	period := math.Max(SweepSecs, float64(n+8)/9.0)
	centre := (math.Mod(secs, period)/period)*float64(n+8) - 4
	out := make([]string, n)
	for i := 0; i < n; i++ {
		lit := math.Max(0, 1-math.Abs(float64(i)-centre)/5.0)
		lit = math.Pow(lit, 1.2)
		out[i] = Blend(p.Dim, peak, 0.9*lit)
	}
	return out
}

func Ramp(stops []string, t float64) string {
	if len(stops) == 0 {
		return WhiteHex
	}
	if len(stops) == 1 {
		return stops[0]
	}
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	pos := t * float64(len(stops)-1)
	i := int(pos)
	if i >= len(stops)-1 {
		i = len(stops) - 2
	}
	return Blend(stops[i], stops[i+1], pos-float64(i))
}

// Mark renders the 6-row script 'f' Braille mark colored along the 8-stop sunset spectrum.
func Mark(p Palette) []string {
	stops := p.Stops[:]
	rows := make([]string, len(BrandMark))
	scaleMax := float64(len(brandScale) - 1)
	for rIdx, cellsStr := range BrandMark {
		cells := []rune(cellsStr)
		along := []rune(BrandAlong[rIdx])
		var row strings.Builder
		for i, ch := range cells {
			if ch == ' ' {
				row.WriteRune(' ')
				continue
			}
			at := '0'
			if i < len(along) {
				at = along[i]
			}
			idx := strings.IndexRune(brandScale, at)
			if idx < 0 {
				idx = 0
			}
			col := Ramp(stops, float64(idx)/scaleMax)
			row.WriteString(StyleFG(col).Render(string(ch)))
		}
		if len(cells) < BrandWidth {
			row.WriteString(strings.Repeat(" ", BrandWidth-len(cells)))
		}
		rows[rIdx] = row.String()
	}
	return rows
}

// Banner renders the welcome banner with mark, version, slogan, and info lines.
func Banner(p Palette, version string, lines []string, drawn bool) []string {
	head := StyleFGBold(p.Text).Render(BrandName) + StyleFG(p.Dim).Render("  v"+version)
	slogan := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Dim)).Italic(true).Render(BrandSlogan)
	beside := make([]string, 0, 4+len(lines))
	beside = append(beside, "", head, slogan, "")
	beside = append(beside, lines...)
	if !drawn {
		out := make([]string, 0, len(beside))
		for _, row := range beside[1:] {
			out = append(out, "  "+row)
		}
		return out
	}
	drawing := Mark(p)
	for len(drawing) < len(beside) {
		drawing = append(drawing, strings.Repeat(" ", BrandWidth))
	}
	out := make([]string, len(drawing))
	for i, row := range drawing {
		text := ""
		if i < len(beside) {
			text = beside[i]
		}
		if text != "" {
			out[i] = "  " + row + "   " + text
		} else {
			out[i] = "  " + row
		}
	}
	return out
}

// BarWidth returns how many cells the footer context bar gets for a terminal width.
func BarWidth(columns int, kind string) int {
	if columns < 72 {
		return 0
	}
	if kind == "wide" {
		switch {
		case columns < 90:
			return 16
		case columns < 100:
			return 24
		case columns < 140:
			return 40
		default:
			return 48
		}
	}
	switch {
	case columns < 90:
		return 12
	case columns < 100:
		return 16
	case columns < 140:
		return 24
	default:
		return 32
	}
}

func BarCells(pct float64, n int, p Palette, heat, head, trail, glint, afterglow, freed float64, kind string) []MeterCell {
	if n <= 0 {
		return nil
	}
	if kind == "block" {
		return blockBarCells(pct, n, p, heat, head, trail, glint, afterglow, freed)
	}
	accent := strings.ToLower(p.Accent)
	ke := pct / 100.0 * float64(n)
	ek := int(ke)
	if ek > n-1 {
		ek = n - 1
	}
	fr := ke - float64(int(ke))
	last := ek - 1
	if fr >= 0.5 || ke >= float64(n) {
		last = ek
	}
	if pct >= 0.5 && last < 0 {
		last = 0
	}
	cells := make([]MeterCell, 0, n)
	for k := 0; k < n; k++ {
		if k <= last {
			toward := math.Min(1.0, (float64(k)+0.5)/math.Max(ke, 1))
			c := Blend(accent, WhiteHex, heat*(0.2+0.65*toward*toward))
			if k == last && head > 0.02 {
				c = Blend(c, WhiteHex, head)
			}
			cells = append(cells, MeterCell{Ch: "━", FG: c})
			continue
		}
		c := p.Rule
		d := float64(k) + 0.5 - ke
		if trail > 0.5 && d < trail {
			c = Blend(c, Blend(accent, WhiteHex, 0.55+heat*0.4), math.Pow(1-d/trail, 1.1))
		} else if afterglow > 0 && float64(k) < freed {
			c = Blend(c, accent, 0.4*afterglow*math.Max(0.0, 1-d/math.Max(2.0, (freed-ke)*0.7)))
		}
		cells = append(cells, MeterCell{Ch: "━", FG: c})
	}
	if glint > 0.05 {
		for k := range cells {
			g := glint * math.Max(0.0, 1-math.Abs(float64(k)+0.5-ke)/4.0)
			if g > 0.05 && cells[k].FG != "" {
				cells[k].FG = Blend(cells[k].FG, WhiteHex, g)
			}
		}
	}
	return cells
}

func blockBarCells(pct float64, n int, p Palette, heat, head, trail, glint, afterglow, freed float64) []MeterCell {
	accent := strings.ToLower(p.Accent)
	minSlice := 0.0
	if pct > 0.25 {
		minSlice = 1.0 / 8.0
	}
	ke := math.Max(pct/100.0*float64(n), minSlice)
	edge := int(math.Ceil(ke)) - 1
	if edge < 0 {
		edge = 0
	} else if edge > n-1 {
		edge = n - 1
	}
	cells := make([]MeterCell, 0, n)
	for k := 0; k < n; k++ {
		toward := math.Min(1.0, (float64(k)+0.5)/math.Max(ke, 1))
		fill := Blend(accent, WhiteHex, heat*(0.2+0.65*toward*toward))
		if k == edge && head > 0.02 {
			fill = Blend(fill, WhiteHex, head)
		}
		if g := glint * math.Max(0.0, 1-math.Abs(float64(k)+0.5-ke)/4.0); g > 0.05 {
			fill = Blend(fill, WhiteHex, g)
		}
		track := p.Rule
		d := float64(k) + 0.5 - ke
		if trail > 0.5 && d > 0 && d < trail {
			track = Blend(track, Blend(accent, WhiteHex, 0.55+heat*0.4), math.Pow(1-d/trail, 1.1))
		} else if afterglow > 0 && float64(k) < freed && d > 0 {
			track = Blend(track, accent, 0.4*afterglow*math.Max(0.0, 1-d/math.Max(2.0, (freed-ke)*0.7)))
		}
		eighths := int(math.Round(math.Min(1.0, math.Max(0.0, ke-float64(k))) * 8))
		if eighths >= 8 {
			cells = append(cells, MeterCell{Ch: "█", FG: fill})
		} else if eighths <= 0 {
			cells = append(cells, MeterCell{Ch: "█", FG: track})
		} else {
			cells = append(cells, MeterCell{Ch: string(BarParts[eighths]), FG: fill, BG: track})
		}
	}
	return cells
}

// FooterBar renders the context bar at rest followed by percentage.
func FooterBar(level float64, n int, p Palette, kind string) string {
	cells := BarCells(level*100, n, p, 0, 0, 0, 0, 0, 0, kind)
	cells = append(cells, MeterCell{Ch: " "})
	num := fmt.Sprintf("%3d%%", int(math.Round(level*100)))
	for _, ch := range num {
		cells = append(cells, MeterCell{Ch: string(ch), FG: p.Dim})
	}
	return RenderCells(cells)
}

type sparkParticle struct {
	vx, vy, life, delay float64
}

// Slam animates the context bar shrinkage effect when the model or user edits context.
type Slam struct {
	A, B      float64 // percentages 0..100
	Note      string
	Doing     string
	DoneLabel string
	T0        time.Time
	sparks    []sparkParticle
	topSpeed  float64
}

func NewSlam(before, after float64, note string, byModel bool) *Slam {
	clamp01 := func(v float64) float64 {
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}
	doing := "Loading your edited context"
	doneLabel := "You edited the context"
	if byModel {
		doing = "The model is editing its own context"
		doneLabel = "The model edited its own context"
	}
	s := &Slam{
		A:         clamp01(before) * 100,
		B:         clamp01(after) * 100,
		Note:      note,
		Doing:     doing,
		DoneLabel: doneLabel,
		T0:        time.Now(),
	}
	rnd := rand.New(rand.NewSource(44))
	for i := 0; i < 24; i++ {
		ang := rnd.Float64() * 2 * math.Pi
		v := 0.5 + rnd.Float64()*1.2
		s.sparks = append(s.sparks, sparkParticle{
			vx:    math.Cos(ang) * v * 1.3,
			vy:    math.Sin(ang) * v * 0.22,
			life:  14 + rnd.Float64()*16,
			delay: rnd.Float64() * 3,
		})
	}
	top := 0.0
	for f := SlamGO; f <= SlamHIT; f++ {
		spd := math.Abs(s.Edge(float64(f)) - s.Edge(float64(f-1)))
		if spd > top {
			top = spd
		}
	}
	if top <= 0 {
		top = 1
	}
	s.topSpeed = top
	return s
}

func (s *Slam) Clock(now time.Time) float64 {
	return now.Sub(s.T0).Seconds() * SlamFPS
}

func (s *Slam) Done(now time.Time) bool {
	return s.Clock(now) >= SlamTOTAL
}

func (s *Slam) LineCells(p Palette) []MeterCell {
	cells := []MeterCell{{Ch: " "}, {Ch: "◆", FG: p.Text}, {Ch: " "}}
	for _, ch := range s.DoneLabel {
		cells = append(cells, MeterCell{Ch: string(ch), FG: p.Text, Bold: true})
	}
	if s.Note != "" {
		for _, ch := range " · " {
			cells = append(cells, MeterCell{Ch: string(ch), FG: p.Dim})
		}
		for _, ch := range s.Note {
			cells = append(cells, MeterCell{Ch: string(ch), FG: p.Text})
		}
	}
	return cells
}

func (s *Slam) ResultText() string {
	if s.Note != "" {
		return "◆ " + s.DoneLabel + " · " + s.Note
	}
	return "◆ " + s.DoneLabel
}

func (s *Slam) Edge(f float64) float64 {
	if f < SlamARM {
		return s.A
	}
	pull := math.Min(2.5, (100-s.A)/2.0)
	if f < SlamGO {
		u := (f - SlamARM) / float64(SlamGO-SlamARM)
		return s.A + pull*(1-math.Pow(1-u, 3))
	}
	if f < SlamHIT {
		u := (f - SlamGO) / float64(SlamHIT-SlamGO)
		return s.A + pull + (s.B-s.A-pull)*math.Pow(u, 4)
	}
	t := f - SlamHIT
	return math.Max(0, s.B+2.6*math.Exp(-t/5.0)*math.Sin(t*0.8))
}

// StageLines renders the 4 animated stage rows between activity line and composer.
func (s *Slam) StageLines(width int, p Palette, originCol, originCells int, now time.Time, kind string) []string {
	if width < 20 {
		width = 20
	}
	g := s.Clock(now)
	f := g - SlamTRAVEL - SlamWAIT
	rows := make([][]MeterCell, StageRows)
	for r := 0; r < StageRows; r++ {
		rows[r] = make([]MeterCell, width)
		for c := 0; c < width; c++ {
			rows[r][c] = MeterCell{Ch: " "}
		}
	}

	tx, tn := 10, originCells
	var x, n int
	pct, heat, head, trail, glint, afterglow := s.A, 0.0, 0.0, 0.0, 0.0, 0.0
	hit := false

	switch {
	case g < SlamTRAVEL:
		u := Ease(g / SlamTRAVEL)
		x = int(math.Round(float64(originCol) + float64(tx-originCol)*u))
		n = int(math.Round(float64(originCells) + float64(tn-originCells)*u))
		if n < 4 {
			n = 4
		}
	case f < SlamEND+SlamHOLD:
		x, n = tx, tn
		hit = f >= SlamHIT
		ht := f - SlamHIT
		pct = s.Edge(f)
		span := math.Max(s.A/math.Max(s.B, 0.1)-1, 0.01)
		fade := 1.0
		if hit {
			fade = math.Max(0.0, 1-ht/float64(SlamEND-SlamHIT-6))
			heat = fade * math.Exp(-ht/14.0)
			head = fade * math.Exp(-ht/5.0)
			if ht < 9 {
				glint = math.Exp(-ht / 2.2)
			}
		} else {
			if f < SlamGO {
				u := math.Min(1.0, math.Max(0.0, (f-SlamARM)/float64(SlamGO-SlamARM)))
				heat = 0.12 * u
				speed := math.Abs(s.Edge(f)-s.Edge(f-1)) / s.topSpeed
				head = 0.3*u + 0.7*math.Min(1.0, speed*1.5)
				trail = math.Min(float64(n)*0.5, speed*float64(n)*0.6)
			} else {
				heat = math.Max(0.12, (s.A/math.Max(pct, math.Max(s.B, 0.1))-1)/span)
				speed := math.Abs(s.Edge(f)-s.Edge(f-1)) / s.topSpeed
				head = 0.3 + 0.7*math.Min(1.0, speed*1.5)
				trail = math.Min(float64(n)*0.5, speed*float64(n)*0.6)
				afterglow = 1.0
			}
		}
	default:
		u := Ease((g - SlamTRAVEL - SlamWAIT - SlamEND - SlamHOLD) / SlamTRAVEL)
		pct = s.B
		x = int(math.Round(float64(tx) + float64(originCol-tx)*u))
		n = int(math.Round(float64(tn) + float64(originCells-tn)*u))
		if n < 4 {
			n = 4
		}
	}
	if x > width-n-6 {
		x = width - n - 6
	}
	if x < 0 {
		x = 0
	}

	var label []MeterCell
	if hit {
		label = s.LineCells(p)
		label[1] = MeterCell{
			Ch:   "◆",
			FG:   Blend(p.Text, Hot(p), math.Exp(-(f-SlamHIT)/4.0)),
			Bold: f-SlamHIT < 12,
		}
	} else {
		secs := g / SlamFPS
		pulse := 0.5 - 0.5*math.Cos(2*math.Pi*secs/PulseSecs)
		glyphIdx := int(pulse * 3)
		if glyphIdx > 2 {
			glyphIdx = 2
		}
		mark := MeterCell{
			Ch:   string([]rune("◇◈◆")[glyphIdx]),
			FG:   Blend(p.Dim, Hot(p), 0.2+0.8*pulse),
			Bold: pulse > 0.66,
		}
		shim := Shimmer(len(s.Doing), secs, p)
		label = append(label, MeterCell{Ch: " "}, mark, MeterCell{Ch: " "})
		for i, ch := range s.Doing {
			col := p.Dim
			if i < len(shim) {
				col = shim[i]
			}
			label = append(label, MeterCell{Ch: string(ch), FG: col})
		}
	}
	for i := 0; i < len(label) && i < width; i++ {
		rows[1][i] = label[i]
	}
	if x >= 8 {
		for i, ch := range "context" {
			rows[2][x-8+i] = MeterCell{Ch: string(ch), FG: p.Dim}
		}
	}
	for i, c := range BarCells(pct, n, p, heat, head, trail, glint, afterglow, s.A/100.0*float64(n), kind) {
		if x+i < width {
			rows[2][x+i] = c
		}
	}
	num := fmt.Sprintf("%3d%%", int(math.Round(pct)))
	for i, ch := range num {
		if x+n+1+i < width {
			rows[2][x+n+1+i] = MeterCell{Ch: string(ch), FG: Blend(p.Dim, Hot(p), heat), Bold: heat > 0.3}
		}
	}

	if hit {
		ht := f - SlamHIT
		tip := float64(x) + s.B/100.0*float64(n)
		type litCell struct {
			lit   float64
			glyph string
		}
		litAt := map[[2]int]litCell{}
		for _, sp := range s.sparks {
			lt := ht - sp.delay
			if lt < 0.5 || lt > sp.life {
				continue
			}
			for _, pair := range [][2]float64{{0.0, 1.0}, {1.0, 0.5}, {2.0, 0.22}} {
				u := lt - pair[0]
				if u < 0 {
					continue
				}
				k := (1 - math.Pow(0.86, u)) / 0.14
				sx := tip + sp.vx*k
				sy := 2.5 + sp.vy*k + 0.006*u*u
				cx, cy := int(math.Floor(sx)), int(math.Floor(sy))
				if cy < 0 || cy >= StageRows || cx < 0 || cx >= width {
					continue
				}
				lit := (1 - lt/sp.life) * pair[1]
				frac := sy - float64(cy)
				glyph := "."
				if frac < 0.36 {
					glyph = "˙"
				} else if frac < 0.64 {
					glyph = "·"
				}
				key := [2]int{cx, cy}
				if prev, ok := litAt[key]; !ok || lit > prev.lit {
					litAt[key] = litCell{lit: lit, glyph: glyph}
				}
			}
		}
		textEnd := len(label) + 1
		for key, lc := range litAt {
			cx, cy := key[0], key[1]
			if rows[cy][cx].Ch == " " && !(cy == 1 && cx < textEnd) {
				col := Blend(Blend(p.Rule, p.Accent, 0.4), Blend(p.Accent, Hot(p), lc.lit), 0.3+0.7*lc.lit)
				rows[cy][cx] = MeterCell{Ch: lc.glyph, FG: col, Bold: lc.lit > 0.7}
			}
		}
		if ht < 8 {
			rVal := rand.New(rand.NewSource(int64(f))).Float64()
			shake := int(math.Round((rVal - 0.5) * 3.2 * math.Exp(-ht/3.5)))
			if shake > 1 {
				shake = 1
			} else if shake < -1 {
				shake = -1
			}
			if shake > 0 {
				for r := range rows {
					rows[r] = append([]MeterCell{{Ch: " "}}, rows[r][:len(rows[r])-1]...)
				}
			} else if shake < 0 {
				for r := range rows {
					rows[r] = append(rows[r][1:], MeterCell{Ch: " "})
				}
			}
		}
	}

	out := make([]string, StageRows)
	for r := 0; r < StageRows; r++ {
		out[r] = RenderCells(rows[r])
	}
	return out
}
