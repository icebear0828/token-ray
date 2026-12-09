package calculator

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strings"
	"sync"
)

// dateSuffixRe matches trailing date suffixes like -20250929, -20251101.
var dateSuffixRe = regexp.MustCompile(`-\d{8}$`)

// variantSuffixes lists known named variant suffixes in longest-first order
// so multi-segment suffixes (e.g. -extra-low) match before shorter tails (-low).
var variantSuffixes = []string{
	"-extra-low",
	"-thinking",
	"-preview",
	"-xhigh",
	"-medium",
	"-high",
	"-low",
}

// stripOneVariantSuffix strips one trailing date, effort/tier, thinking/preview,
// or single-letter internal rollout suffix (e.g. -n, -a, -b, -c, -d).
func stripOneVariantSuffix(model string) (string, bool) {
	if trimmed := dateSuffixRe.ReplaceAllString(model, ""); trimmed != model && trimmed != "" && !strings.HasSuffix(trimmed, "-") {
		return trimmed, true
	}
	for _, suffix := range variantSuffixes {
		if strings.HasSuffix(model, suffix) {
			prefix := model[:len(model)-len(suffix)]
			if len(prefix) > 0 && prefix[len(prefix)-1] != '-' {
				return prefix, true
			}
		}
	}
	// Single lowercase ASCII letter internal variant suffix (e.g. -n, -a, -b).
	// Require prefix length >= 2 (and not ending in '-') so short strings like "a-b"
	// or bare "-n" are not mangled.
	if len(model) >= 4 && model[len(model)-2] == '-' {
		last := model[len(model)-1]
		if last >= 'a' && last <= 'z' && model[len(model)-3] != '-' {
			return model[:len(model)-2], true
		}
	}
	return model, false
}

// NormalizeModelName strips known variant suffixes from a model name so that
// unknown variants fall back to their base model's pricing.
//
// Rules applied repeatedly until stable:
//  1. Strip trailing date suffix (e.g. -20250929)
//  2. Strip known variant/effort suffixes (-extra-low, -thinking, -preview, -xhigh, -medium, -high, -low)
//  3. Strip single-letter internal rollout suffixes (e.g. -n, -a, -b, -c, -d)
//
// The function returns the stripped name. If no stripping applies the input is
// returned unchanged.
func NormalizeModelName(model string) string {
	for {
		next, stripped := stripOneVariantSuffix(model)
		if !stripped {
			return model
		}
		model = next
	}
}

type ModelPrice struct {
	InputPricePerM         float64 `json:"input_price_per_m"`
	CachedPricePerM        float64 `json:"cached_price_per_m"`
	CacheCreationPricePerM float64 `json:"cache_creation_price_per_m"`
	OutputPricePerM        float64 `json:"output_price_per_m"`
}

type PricingTable struct {
	Models map[string]ModelPrice `json:"models"`
}

type Calculator struct {
	mu     sync.RWMutex
	base   map[string]ModelPrice
	custom map[string]ModelPrice
	prices PricingTable
}

// NewFromBytes creates a Calculator from raw JSON pricing data.
func NewFromBytes(data []byte) (*Calculator, error) {
	var pt PricingTable
	if err := json.Unmarshal(data, &pt); err != nil {
		return nil, fmt.Errorf("unmarshal pricing table: %w", err)
	}
	if pt.Models == nil {
		pt.Models = make(map[string]ModelPrice)
	}
	base := make(map[string]ModelPrice, len(pt.Models))
	maps.Copy(base, pt.Models)
	return &Calculator{
		base:   base,
		custom: make(map[string]ModelPrice),
		prices: pt,
	}, nil
}

// New creates a Calculator by reading a pricing JSON file from disk.
func New(pricingFilePath string) (*Calculator, error) {
	data, err := os.ReadFile(pricingFilePath)
	if err != nil {
		return nil, fmt.Errorf("read pricing file: %w", err)
	}
	return NewFromBytes(data)
}

// ReplaceBasePricing atomically replaces the base pricing table from JSON while
// preserving any custom overrides applied via UpdatePrices or LoadCustomPrices.
// It reports whether the effective pricing map changed.
func (c *Calculator) ReplaceBasePricing(data []byte) (bool, error) {
	var pt PricingTable
	if err := json.Unmarshal(data, &pt); err != nil {
		return false, fmt.Errorf("unmarshal pricing table: %w", err)
	}
	if pt.Models == nil {
		pt.Models = make(map[string]ModelPrice)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	merged := make(map[string]ModelPrice, len(pt.Models)+len(c.custom))
	maps.Copy(merged, pt.Models)
	maps.Copy(merged, c.custom)

	changed := !maps.Equal(c.prices.Models, merged)
	c.base = pt.Models
	c.prices.Models = merged
	return changed, nil
}

// UpdatePrices merges custom pricing into the calculator.
func (c *Calculator) UpdatePrices(customPrices map[string]ModelPrice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.custom == nil {
		c.custom = make(map[string]ModelPrice, len(customPrices))
	}
	if c.prices.Models == nil {
		c.prices.Models = make(map[string]ModelPrice, len(customPrices))
	}
	for k, v := range customPrices {
		c.custom[k] = v
		c.prices.Models[k] = v
	}
}

// LoadCustomPrices reads a JSON file containing a map of ModelPrice and merges it.
func (c *Calculator) LoadCustomPrices(filepath string) error {
	data, err := os.ReadFile(filepath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // silently ignore if no custom pricing exists
		}
		return err
	}
	var custom map[string]ModelPrice
	if err := json.Unmarshal(data, &custom); err != nil {
		return err
	}
	c.UpdatePrices(custom)
	return nil
}

// lookupPrice returns the ModelPrice for model, applying fallback normalization
// when an exact match is not found in the pricing table. The caller must NOT
// hold c.mu when calling this function.
func (c *Calculator) lookupPrice(model string) (ModelPrice, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// 1. Exact match always wins (preserves e.g. gemini-3-pro-high, claude-opus-4-6).
	if p, ok := c.prices.Models[model]; ok {
		return p, true
	}

	// 2. Progressive suffix stripping so intermediate exact entries win
	//    (e.g. custom-preview-only-20260501 -> custom-preview-only,
	//    gemini-3-pro-high-n -> gemini-3-pro-high) before stripping further.
	candidate := model
	for {
		next, stripped := stripOneVariantSuffix(candidate)
		if !stripped {
			return ModelPrice{}, false
		}
		if p, ok := c.prices.Models[next]; ok {
			return p, true
		}
		candidate = next
	}
}

// CalculateCost takes the specific token metrics and returns the estimated USD cost.
// When the exact model name is not found in the pricing table, it falls back to a
// normalized base name (stripping date/thinking/preview suffixes).
func (c *Calculator) CalculateCost(model string, inputTokens, cachedTokens, cacheCreationTokens, outputTokens int) (float64, error) {
	price, ok := c.lookupPrice(model)
	if !ok {
		return 0, nil // unknown model, skip silently
	}

	baseInput := inputTokens - cachedTokens - cacheCreationTokens
	if baseInput < 0 {
		baseInput = 0
	}

	inputCost := (float64(baseInput) / 1_000_000.0) * price.InputPricePerM
	cachedCost := (float64(cachedTokens) / 1_000_000.0) * price.CachedPricePerM
	cacheCreationCost := (float64(cacheCreationTokens) / 1_000_000.0) * price.CacheCreationPricePerM
	outputCost := (float64(outputTokens) / 1_000_000.0) * price.OutputPricePerM

	return inputCost + cachedCost + cacheCreationCost + outputCost, nil
}

// GetModelPrice returns the price table for a specific model, applying fallback
// normalization when an exact match is not found.
func (c *Calculator) GetModelPrice(model string) (ModelPrice, bool) {
	return c.lookupPrice(model)
}

// ListModels returns all model names in the pricing table.
func (c *Calculator) ListModels() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	models := make([]string, 0, len(c.prices.Models))
	for m := range c.prices.Models {
		models = append(models, m)
	}
	return models
}

// CalculateCostNoCaching computes a hypothetical cost where cached tokens are
// charged at the full input price instead of the discounted cached price.
// Falls back to normalized model name when exact match is not found.
func (c *Calculator) CalculateCostNoCaching(model string, inputTokens, cachedTokens, cacheCreationTokens, outputTokens int) (float64, error) {
	price, ok := c.lookupPrice(model)
	if !ok {
		return 0, nil
	}
	// Treat ALL input tokens (including cached and cache_creation) at full input price
	inputCost := (float64(inputTokens) / 1_000_000.0) * price.InputPricePerM
	outputCost := (float64(outputTokens) / 1_000_000.0) * price.OutputPricePerM
	return inputCost + outputCost, nil
}
