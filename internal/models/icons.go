package models

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"

	"freehand/internal/assets"
)

var (
	iconSlugRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,60}$`)
	iconDatedRe = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2}|\d{4}|latest|preview|free|thinking|exp)$`)
	iconSplitRe = regexp.MustCompile(`[^a-z0-9]+`)
	iconAlpha3  = regexp.MustCompile(`[a-z]{3}`)
	iconAlpha2  = regexp.MustCompile(`[a-z]{2}`)
	iconDigits  = regexp.MustCompile(`\d+$`)

	iconOnce sync.Once
	iconIdx  iconIndex
)

type iconIndex struct {
	Icons    []string          `json:"icons"`
	Models   map[string]string `json:"models"`
	Families map[string]string `json:"families"`
	FamilyOf map[string]string `json:"family_of"`
	Heads    []string          `json:"heads"`
	SVGMap   map[string]string `json:"svg"`

	iconSet map[string]bool
	headSet map[string]bool
}

func getIconIndex() *iconIndex {
	iconOnce.Do(func() {
		_ = json.Unmarshal(assets.ModelIconsJSON, &iconIdx)
		iconIdx.iconSet = make(map[string]bool, len(iconIdx.Icons))
		for _, ic := range iconIdx.Icons {
			iconIdx.iconSet[ic] = true
		}
		iconIdx.headSet = make(map[string]bool, len(iconIdx.Heads))
		for _, h := range iconIdx.Heads {
			iconIdx.headSet[h] = true
		}
	})
	return &iconIdx
}

func normIconWord(name string) string {
	parts := iconSplitRe.Split(strings.ToLower(name), -1)
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "-")
}

func baseIconName(name string) string {
	slashParts := strings.Split(name, "/")
	last := slashParts[len(slashParts)-1]
	colonParts := strings.SplitN(last, ":", 2)
	s := strings.TrimLeft(colonParts[0], "~")
	n := normIconWord(s)
	for iconDatedRe.MatchString(n) {
		n = iconDatedRe.ReplaceAllString(n, "")
	}
	return n
}

func brandIcon(word string, icons map[string]bool, loose bool) string {
	word = normIconWord(word)
	if word == "" {
		return ""
	}
	tries := []string{
		word,
		iconDigits.ReplaceAllString(word, ""),
		strings.ReplaceAll(word, "-", ""),
		strings.SplitN(word, "-", 2)[0],
	}
	for _, t := range append([]string{}, tries...) {
		if strings.HasSuffix(t, "ai") && len(t) > 4 {
			tries = append(tries, t[:len(t)-2])
		}
	}
	seen := map[string]bool{}
	for _, t := range tries {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		if icons[t+"-color"] {
			return t + "-color"
		}
		if icons[t] {
			return t
		}
	}
	if loose && len(word) >= 4 {
		compact := strings.ReplaceAll(word, "-", "")
		sorted := make([]string, 0, len(icons))
		for ic := range icons {
			sorted = append(sorted, ic)
		}
		sort.Strings(sorted)
		for _, ic := range sorted {
			if strings.HasPrefix(ic, compact) && strings.HasSuffix(ic, "-color") {
				return ic
			}
		}
		for _, ic := range sorted {
			if strings.HasPrefix(ic, compact) {
				return ic
			}
		}
	}
	return ""
}

// IconFor returns the icon slug for model, or "" when unknown.
func IconFor(model string) string {
	idx := getIconIndex()
	if len(idx.iconSet) == 0 || model == "" {
		return ""
	}
	parts := strings.Split(model, "/")
	var hints []string
	if len(parts) > 1 {
		for _, p := range parts[:len(parts)-1] {
			hints = append(hints, normIconWord(p))
		}
	}
	words := strings.Split(baseIconName(model), "-")
	foundAt, maker, family := -1, "", ""
	for i := 0; i < len(words); i++ {
		name := strings.Join(words[i:], "-")
		if m, ok := idx.Models[name]; ok {
			foundAt, maker, family = i, m, idx.FamilyOf[name]
			break
		}
		maxJ := i + 3
		if maxJ > len(words) {
			maxJ = len(words)
		}
		for j := maxJ; j > i; j-- {
			cand := strings.Join(words[i:j], "-")
			if m, ok := idx.Families[cand]; ok {
				foundAt, maker, family = i, m, cand
				goto found
			}
		}
	}
found:
	var named []string
	for _, w := range words {
		if idx.headSet[iconDigits.ReplaceAllString(w, "")] {
			named = append(named, w)
		}
	}
	if foundAt < 0 {
		for _, w := range append(append([]string{}, named...), words...) {
			if iconAlpha3.MatchString(w) {
				if got := brandIcon(w, idx.iconSet, false); got != "" {
					return got
				}
			}
		}
		for _, h := range hints {
			if got := brandIcon(h, idx.iconSet, false); got != "" {
				return got
			}
		}
		return ""
	}

	type attempt struct {
		word  string
		loose bool
	}
	var tries []attempt
	tries = append(tries, attempt{words[foundAt], false})
	for _, w := range named {
		tries = append(tries, attempt{w, false})
	}
	if family != "" {
		tries = append(tries, attempt{strings.SplitN(family, "-", 2)[0], false})
		tries = append(tries, attempt{idx.Families[family], true})
	}
	tries = append(tries, attempt{maker, true})
	for _, h := range hints {
		tries = append(tries, attempt{h, true})
	}
	for _, tr := range tries {
		if tr.word != "" && iconAlpha2.MatchString(tr.word) {
			if got := brandIcon(tr.word, idx.iconSet, tr.loose); got != "" {
				return got
			}
		}
	}
	return ""
}

// IconsFor resolves icon slugs for a slice of model names.
func IconsFor(names []string) map[string]string {
	out := make(map[string]string, len(names))
	for _, n := range names {
		out[n] = IconFor(n)
	}
	return out
}

// SVG returns the bundled SVG bytes for icon slug, or nil if not found.
func SVG(slug string) []byte {
	if !iconSlugRe.MatchString(slug) {
		return nil
	}
	body, ok := getIconIndex().SVGMap[slug]
	if !ok || body == "" {
		return nil
	}
	return []byte(body)
}
