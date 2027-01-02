package runtime

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"gopkg.in/yaml.v3"
)

var Version = "0.1.5"

const (
	LongContextAbove    = 272_000
	DefaultBashTimeout  = 120
	DefaultMaxChars     = 40_000
	DefaultMaxLineWidth = 120
)

// PriceTier defines USD per 1M token pricing.
type PriceTier struct {
	Input       float64
	CachedInput float64
	CacheWrite  float64
	Output      float64
	LongAbove   int
	Long        *PriceTier
}

// BuiltinPricing mirrors upstream PRICING in src/nowt/runtime/agent.py.
var BuiltinPricing = map[string]PriceTier{
	// OpenAI
	"gpt-6.2-astra": {Input: 8, CachedInput: 0.40, CacheWrite: 10, Output: 40, LongAbove: 272_000, Long: &PriceTier{Input: 16, CachedInput: 0.80, CacheWrite: 20, Output: 60}},
	"gpt-6.2-sol":   {Input: 2, CachedInput: 0.10, CacheWrite: 2.50, Output: 10, LongAbove: 272_000, Long: &PriceTier{Input: 4, CachedInput: 0.20, CacheWrite: 5, Output: 15}},
	"gpt-6.1-sol":   {Input: 2, CachedInput: 0.10, CacheWrite: 2.50, Output: 10, LongAbove: 272_000, Long: &PriceTier{Input: 4, CachedInput: 0.20, CacheWrite: 5, Output: 15}},
	"gpt-6.1-terra": {Input: 1, CachedInput: 0.05, CacheWrite: 1.25, Output: 5, LongAbove: 272_000, Long: &PriceTier{Input: 2, CachedInput: 0.10, CacheWrite: 2.50, Output: 7.50}},
	"gpt-6-astra":   {Input: 10, CachedInput: 1, CacheWrite: 12.50, Output: 50, LongAbove: 272_000, Long: &PriceTier{Input: 20, CachedInput: 2, CacheWrite: 25, Output: 75}},
	"gpt-6-sol":     {Input: 2, CachedInput: 0.20, CacheWrite: 2.50, Output: 10, LongAbove: 272_000, Long: &PriceTier{Input: 4, CachedInput: 0.40, CacheWrite: 5, Output: 15}},
	"gpt-6-luna":    {Input: 0.10, CachedInput: 0.01, CacheWrite: 0.125, Output: 0.50, LongAbove: 272_000, Long: &PriceTier{Input: 0.20, CachedInput: 0.02, CacheWrite: 0.25, Output: 0.75}},
	"gpt-5.6-sol":   {Input: 4, CachedInput: 0.40, CacheWrite: 5, Output: 20, LongAbove: 272_000, Long: &PriceTier{Input: 8, CachedInput: 0.80, CacheWrite: 10, Output: 30}},
	"gpt-5.6-terra": {Input: 2, CachedInput: 0.20, CacheWrite: 2.50, Output: 12, LongAbove: 272_000, Long: &PriceTier{Input: 4, CachedInput: 0.40, CacheWrite: 5, Output: 18}},
	"gpt-5.6-luna":  {Input: 0.20, CachedInput: 0.02, CacheWrite: 0.25, Output: 1.20, LongAbove: 272_000, Long: &PriceTier{Input: 0.40, CachedInput: 0.04, CacheWrite: 0.50, Output: 1.80}},
	// Anthropic
	"claude-fable-5-2":  {Input: 8, CachedInput: 0.20, CacheWrite: 10, Output: 40},
	"claude-fable-5-1":  {Input: 10, CachedInput: 0.25, CacheWrite: 12.50, Output: 50},
	"claude-fable-5":    {Input: 10, CachedInput: 1, CacheWrite: 12.50, Output: 50},
	"claude-opus-5-5":   {Input: 4, CachedInput: 0.20, CacheWrite: 5, Output: 20},
	"claude-opus-5":     {Input: 5, CachedInput: 0.50, CacheWrite: 6.25, Output: 25},
	"claude-opus-4-8":   {Input: 5, CachedInput: 0.50, CacheWrite: 6.25, Output: 25},
	"claude-opus-4-7":   {Input: 5, CachedInput: 0.50, CacheWrite: 6.25, Output: 25},
	"claude-opus-4-6":   {Input: 5, CachedInput: 0.50, CacheWrite: 6.25, Output: 25},
	"claude-opus-4-5":   {Input: 5, CachedInput: 0.50, CacheWrite: 6.25, Output: 25},
	"claude-sonnet-5-5": {Input: 2, CachedInput: 0.20, CacheWrite: 2.50, Output: 10},
	"claude-sonnet-5":   {Input: 2, CachedInput: 0.20, CacheWrite: 2.50, Output: 10},
	"claude-sonnet-4-6": {Input: 3, CachedInput: 0.30, CacheWrite: 3.75, Output: 15},
	"claude-sonnet-4-5": {Input: 3, CachedInput: 0.30, CacheWrite: 3.75, Output: 15},
	"claude-haiku-5-5":  {Input: 0.10, CachedInput: 0.01, CacheWrite: 0.125, Output: 0.50, LongAbove: 100_000, Long: &PriceTier{Input: 0.50, CachedInput: 0.05, CacheWrite: 0.625, Output: 2.50}},
	"claude-haiku-4-5":  {Input: 1, CachedInput: 0.10, CacheWrite: 1.25, Output: 5},
	// Google Gemini
	"gemini-4-neon":       {Input: 3, CachedInput: 0.15, CacheWrite: 3, Output: 15},
	"gemini-4-hydrogen":   {Input: 1.50, CachedInput: 0.075, CacheWrite: 1.50, Output: 7.50},
	"gemini-4-carbon":     {Input: 2, CachedInput: 0.10, CacheWrite: 2, Output: 10},
	"gemini-4-argon":      {Input: 2, CachedInput: 0.10, CacheWrite: 2, Output: 10},
	"gemini-2.5-pro":      {Input: 1.25, CachedInput: 0.125, CacheWrite: 1.25, Output: 10, LongAbove: 200_000, Long: &PriceTier{Input: 2.50, CachedInput: 0.25, CacheWrite: 2.50, Output: 15}},
	"gemini-2.5-flash":    {Input: 0.30, CachedInput: 0.03, CacheWrite: 0.30, Output: 2.50},
	"gemini-2.5-flash-lite": {Input: 0.10, CachedInput: 0.01, CacheWrite: 0.10, Output: 0.40},
	// DeepSeek, Kimi, Qwen, GLM, MiniMax, Mistral, xAI
	"deepseek-v4-pro":     {Input: 0.66, CachedInput: 0.022, CacheWrite: 0.66, Output: 1.98},
	"deepseek-v4.1-flash": {Input: 0.15, CachedInput: 0.003, CacheWrite: 0.15, Output: 0.60},
	"deepseek-v4-flash":   {Input: 0.15, CachedInput: 0.003, CacheWrite: 0.15, Output: 0.60},
	"deepseek-chat":       {Input: 0.28, CachedInput: 0.028, CacheWrite: 0.28, Output: 0.42},
	"deepseek-reasoner":   {Input: 0.28, CachedInput: 0.028, CacheWrite: 0.28, Output: 0.42},
	"kimi-k3.1-pro":       {Input: 2, CachedInput: 0.20, CacheWrite: 2, Output: 10},
	"kimi-k3":             {Input: 2, CachedInput: 0.20, CacheWrite: 3, Output: 10},
	"kimi-k2.7-code":      {Input: 0.60, CachedInput: 0.10, CacheWrite: 0.60, Output: 3.50},
	"kimi-k2.6":           {Input: 0.60, CachedInput: 0.10, CacheWrite: 0.60, Output: 3},
	"qwen3.8-max":         {Input: 2, CachedInput: 0.25, CacheWrite: 2.50, Output: 6},
	"qwen3.8-flash":       {Input: 0.15, CachedInput: 0.016, CacheWrite: 0.20, Output: 0.47},
	"glm-5.3":             {Input: 1.40, CachedInput: 0.26, CacheWrite: 1.40, Output: 4.40},
	"glm-5":               {Input: 1, CachedInput: 0.20, CacheWrite: 1, Output: 3.20},
	"glm-4.7":             {Input: 0.60, CachedInput: 0.11, CacheWrite: 0.60, Output: 2.20},
	"minimax-m3":          {Input: 0.30, CachedInput: 0.06, CacheWrite: 0.30, Output: 1.20, LongAbove: 512_000, Long: &PriceTier{Input: 0.60, CachedInput: 0.12, CacheWrite: 0.60, Output: 2.40}},
	"minimax-m3.1-flash":  {Input: 0.15, CachedInput: 0.015, CacheWrite: 0.15, Output: 0.60},
	"mistral-large-4":     {Input: 0.70, CachedInput: 0.07, CacheWrite: 0.70, Output: 2.10},
	"gpt-oss-120b":        {Input: 0.15, CachedInput: 0.075, CacheWrite: 0.15, Output: 0.60},
	"grok-4.7":            {Input: 2, CachedInput: 0.50, CacheWrite: 2, Output: 6, LongAbove: 200_000, Long: &PriceTier{Input: 4, CachedInput: 1, CacheWrite: 4, Output: 12}},
	"grok-4":              {Input: 3, CachedInput: 0.75, CacheWrite: 3, Output: 15},
}

var baseModelPrefixes = []string{"claude-", "gemini-", "deepseek-", "kimi-", "qwen", "glm-", "minimax-", "grok-"}

// DefaultConfig returns a fresh copy of DEFAULT_CONFIG matching upstream Nowt.
func DefaultConfig() map[string]any {
	return map[string]any{
		"provider":                     "openai-responses",
		"model":                        "gpt-6.1-sol",
		"reasoning_effort":             "high",
		"reasoning_summary":            "auto",
		"auth":                         "auto",
		"api_base":                     nil,
		"api_key_env":                  nil,
		"service_tier":                 nil,
		"workdir":                      ".",
		"shell":                        "auto",
		"bash_timeout_s":               DefaultBashTimeout,
		"tool_output_max_chars":        DefaultMaxChars,
		"max_line_width":               DefaultMaxLineWidth,
		"stream":                       true,
		"parallel_tool_calls":          true,
		"keep_reasoning_items":         true,
		"prompt_cache_key":             true,
		"status_line":                  true,
		"progress_updates":             false,
		"request_user_input":           true,
		"notify_sound":                 false,
		"notify_sound_volume":          50,
		"notify_sound_style":           "still",
		"busy_submit_mode":             "queue",
		"plan_mode":                    false,
		"plan_file":                    "",
		"mid_turn_steering":            "auto",
		"request_max_retries":          4,
		"stream_max_retries":           5,
		"unbounded_connection_retries": true,
		"stream_idle_timeout_ms":       300_000,
		"retry_budget_s":               nil,
		"image_max_bytes":              4_000_000,
		"max_turns":                    nil,
		"max_cost_usd":                 nil,
		"compaction": map[string]any{
			"enabled":            false,
			"threshold_tokens":   nil,
			"reserve_tokens":     16384,
			"keep_recent_tokens": 20000,
		},
	}
}

// BaseModel normalizes a wire/gateway model string into a canonical BuiltinPricing key.
func BaseModel(model string) string {
	s := strings.SplitN(model, "@", 2)[0]
	parts := strings.Split(s, "/")
	s = parts[len(parts)-1]
	s = strings.SplitN(s, ":", 2)[0]
	low := strings.ToLower(strings.TrimSpace(s))
	if _, ok := BuiltinPricing[low]; ok {
		return low
	}
	for _, pref := range baseModelPrefixes {
		if idx := strings.Index(low, pref); idx > 0 {
			sub := low[idx:]
			if _, ok := BuiltinPricing[sub]; ok {
				return sub
			}
			return sub
		}
	}
	var best string
	for k := range BuiltinPricing {
		if strings.HasSuffix(low, "-"+k) && len(k) > len(best) {
			best = k
		}
	}
	if best != "" {
		return best
	}
	return low
}

// CalculateCost computes USD cost from token counts using config pricing, built-in table, or catalog pricing.
func CalculateCost(model string, cfg map[string]any, catalogTier *PriceTier, inp, cached, write, out int, usageCost *float64) (float64, bool) {
	if raw, ok := cfg["pricing_per_token"].(map[string]any); ok && len(raw) > 0 {
		inRate := CfgFloat(raw, "input", 0)
		cachedRate := CfgFloat(raw, "cached_input", inRate)
		writeRate := CfgFloat(raw, "cache_write", inRate)
		outRate := CfgFloat(raw, "output", 0)
		plain := inp - cached - write
		if plain < 0 {
			plain = 0
		}
		return float64(plain)*inRate + float64(cached)*cachedRate + float64(write)*writeRate + float64(out)*outRate, true
	}
	var tier *PriceTier
	if t, ok := BuiltinPricing[BaseModel(model)]; ok {
		tier = &t
	} else if catalogTier != nil && (catalogTier.Input > 0 || catalogTier.Output > 0) {
		tier = catalogTier
	}
	if tier != nil {
		active := tier
		thresh := tier.LongAbove
		if thresh == 0 {
			thresh = LongContextAbove
		}
		if inp > thresh && tier.Long != nil {
			active = tier.Long
		}
		cw := active.CacheWrite
		if cw == 0 {
			cw = active.Input
		}
		plain := inp - cached - write
		if plain < 0 {
			plain = 0
		}
		cost := (float64(plain)*active.Input + float64(cached)*active.CachedInput + float64(write)*cw + float64(out)*active.Output) / 1_000_000.0
		return cost, true
	}
	if usageCost != nil {
		return *usageCost, true
	}
	return 0, false
}

// CompactionSettings holds validated compaction configuration.
type CompactionSettings struct {
	Enabled          bool
	ThresholdTokens  *int
	ReserveTokens    int
	KeepRecentTokens int
	ModelOverrides   map[string]CompactionOverride
}

type CompactionOverride struct {
	ThresholdTokens  *int
	ReserveTokens    *int
	KeepRecentTokens *int
}

const maxSafeJSInt = 9007199254740991 // 2^53 - 1

// ValidateCompaction validates and normalizes cfg["compaction"].
func ValidateCompaction(raw any) (map[string]any, CompactionSettings, error) {
	defaults := CompactionSettings{
		Enabled:          false,
		ReserveTokens:    16384,
		KeepRecentTokens: 20000,
		ModelOverrides:   map[string]CompactionOverride{},
	}
	outMap := map[string]any{
		"enabled":            false,
		"threshold_tokens":   nil,
		"reserve_tokens":     16384,
		"keep_recent_tokens": 20000,
	}
	if raw == nil {
		return outMap, defaults, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, defaults, fmt.Errorf("compaction must be a JSON object")
	}
	if v, exists := m["enabled"]; exists {
		b, ok := v.(bool)
		if !ok {
			return nil, defaults, fmt.Errorf("compaction.enabled must be true or false")
		}
		defaults.Enabled = b
		outMap["enabled"] = b
	}
	if v, exists := m["threshold_tokens"]; exists && v != nil {
		iv, ok := asStrictInt(v)
		if !ok || iv <= 0 || iv > maxSafeJSInt {
			return nil, defaults, fmt.Errorf("compaction.threshold_tokens must be a positive integer or null")
		}
		defaults.ThresholdTokens = &iv
		outMap["threshold_tokens"] = iv
	}
	if v, exists := m["reserve_tokens"]; exists && v != nil {
		iv, ok := asStrictInt(v)
		if !ok || iv < 0 || iv > maxSafeJSInt {
			return nil, defaults, fmt.Errorf("compaction.reserve_tokens must be a non-negative integer")
		}
		defaults.ReserveTokens = iv
		outMap["reserve_tokens"] = iv
	}
	if v, exists := m["keep_recent_tokens"]; exists && v != nil {
		iv, ok := asStrictInt(v)
		if !ok || iv < 0 || iv > maxSafeJSInt {
			return nil, defaults, fmt.Errorf("compaction.keep_recent_tokens must be a non-negative integer")
		}
		defaults.KeepRecentTokens = iv
		outMap["keep_recent_tokens"] = iv
	}
	if ovRaw, exists := m["model_overrides"]; exists && ovRaw != nil {
		ovMap, ok := ovRaw.(map[string]any)
		if !ok {
			return nil, defaults, fmt.Errorf("compaction.model_overrides must be an object")
		}
		outOv := map[string]any{}
		for key, item := range ovMap {
			if key == "" {
				return nil, defaults, fmt.Errorf("compaction.model_overrides keys must be non-empty")
			}
			sub, ok := item.(map[string]any)
			if !ok {
				return nil, defaults, fmt.Errorf("compaction.model_overrides[%q] must be an object", key)
			}
			var co CompactionOverride
			cleanedSub := map[string]any{}
			if tv, ok := sub["threshold_tokens"]; ok && tv != nil {
				iv, ok := asStrictInt(tv)
				if !ok || iv <= 0 || iv > maxSafeJSInt {
					return nil, defaults, fmt.Errorf("invalid threshold_tokens in model_overrides[%q]", key)
				}
				co.ThresholdTokens = &iv
				cleanedSub["threshold_tokens"] = iv
			}
			if rv, ok := sub["reserve_tokens"]; ok && rv != nil {
				iv, ok := asStrictInt(rv)
				if !ok || iv < 0 || iv > maxSafeJSInt {
					return nil, defaults, fmt.Errorf("invalid reserve_tokens in model_overrides[%q]", key)
				}
				co.ReserveTokens = &iv
				cleanedSub["reserve_tokens"] = iv
			}
			if kv, ok := sub["keep_recent_tokens"]; ok && kv != nil {
				iv, ok := asStrictInt(kv)
				if !ok || iv < 0 || iv > maxSafeJSInt {
					return nil, defaults, fmt.Errorf("invalid keep_recent_tokens in model_overrides[%q]", key)
				}
				co.KeepRecentTokens = &iv
				cleanedSub["keep_recent_tokens"] = iv
			}
			defaults.ModelOverrides[key] = co
			outOv[key] = cleanedSub
		}
		outMap["model_overrides"] = outOv
	}
	return outMap, defaults, nil
}

func asStrictInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x != math.Trunc(x) {
			return 0, false
		}
		return int(x), true
	default:
		return 0, false
	}
}

func CfgString(cfg map[string]any, key, def string) string {
	if cfg == nil {
		return def
	}
	if s, ok := cfg[key].(string); ok && s != "" {
		return s
	}
	return def
}

func CfgBool(cfg map[string]any, key string, def bool) bool {
	if cfg == nil {
		return def
	}
	if b, ok := cfg[key].(bool); ok {
		return b
	}
	return def
}

func CfgInt(cfg map[string]any, key string, def int) int {
	if cfg == nil {
		return def
	}
	if iv, ok := asStrictInt(cfg[key]); ok {
		return iv
	}
	return def
}

func CfgFloat(cfg map[string]any, key string, def float64) float64 {
	if cfg == nil {
		return def
	}
	switch x := cfg[key].(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return def
	}
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

func CloneMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch tv := v.(type) {
		case map[string]any:
			out[k] = CloneMap(tv)
		case []any:
			cp := make([]any, len(tv))
			copy(cp, tv)
			out[k] = cp
		default:
			out[k] = v
		}
	}
	return out
}

// MarshalYAML2 encodes v with 2-space indentation and trailing newline.
func MarshalYAML2(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	_ = enc.Close()
	return buf.Bytes(), nil
}

// UnmarshalYAMLMap decodes YAML (or JSON) bytes into a normalized map[string]any.
func UnmarshalYAMLMap(raw []byte) (map[string]any, error) {
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]any{}, nil
	}
	var rawVal any
	if err := yaml.Unmarshal(raw, &rawVal); err != nil {
		return nil, err
	}
	if rawVal == nil {
		return map[string]any{}, nil
	}
	norm := NormalizeYAML(rawVal)
	m, ok := norm.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("config must be a mapping/object")
	}
	return m, nil
}

// NormalizeYAML converts YAML-decoded maps and integers into JSON-compatible
// map[string]any / float64 types so existing callers behave identically.
func NormalizeYAML(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[k] = NormalizeYAML(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[fmt.Sprint(k)] = NormalizeYAML(val)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, val := range tv {
			out[i] = NormalizeYAML(val)
		}
		return out
	case int:
		return float64(tv)
	case int64:
		return float64(tv)
	case uint64:
		return float64(tv)
	default:
		return v
	}
}
