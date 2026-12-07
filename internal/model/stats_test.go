package model_test

import (
	"encoding/json"
	"testing"

	"ai-flight-dashboard/internal/model"
)

func TestModelStatsVariantsJSONContract(t *testing.T) {
	withVariants := model.ModelStats{
		Model:  "gemini-3.8-flash",
		Events: 5,
		Variants: []model.ModelVariant{
			{
				RawModel:            "gemini-3.8-flash-n",
				ModelEnum:           "MODEL_PLACEHOLDER_M319",
				Events:              3,
				InputTokens:         1200,
				CachedTokens:        600,
				CacheCreationTokens: 0,
				OutputTokens:        150,
				CostUSD:             0.12,
				LastSeen:            "2026-12-06T12:00:00Z",
			},
		},
	}
	raw, err := json.Marshal(withVariants)
	if err != nil {
		t.Fatal(err)
	}
	var decoded model.ModelStats
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Variants) != 1 || decoded.Variants[0].RawModel != "gemini-3.8-flash-n" || decoded.Variants[0].ModelEnum != "MODEL_PLACEHOLDER_M319" || decoded.Variants[0].LastSeen != "2026-12-06T12:00:00Z" {
		t.Fatalf("unexpected decoded variants: %+v (json=%s)", decoded, raw)
	}

	withoutVariants := model.ModelStats{Model: "claude-opus-4-7", Events: 2}
	rawEmpty, err := json.Marshal(withoutVariants)
	if err != nil {
		t.Fatal(err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rawEmpty, &rawMap); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawMap["variants"]; ok {
		t.Fatalf("expected empty variants to be omitted from JSON, got %s", rawEmpty)
	}
}

func TestCacheHitRatePercent(t *testing.T) {
	tests := []struct {
		name         string
		inputTokens  int
		cachedTokens int
		want         float64
	}{
		{name: "calculates cached share", inputTokens: 1000, cachedTokens: 250, want: 25},
		{name: "returns zero without input tokens", inputTokens: 0, cachedTokens: 250, want: 0},
		{name: "returns zero without cached tokens", inputTokens: 1000, cachedTokens: 0, want: 0},
		{name: "caps impossible rates", inputTokens: 100, cachedTokens: 250, want: 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := model.CacheHitRatePercent(tt.inputTokens, tt.cachedTokens)
			if got != tt.want {
				t.Fatalf("expected %.1f, got %.1f", tt.want, got)
			}
		})
	}
}
