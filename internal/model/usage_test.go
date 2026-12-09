package model_test

import (
	"encoding/json"
	"testing"
	"time"

	"ai-flight-dashboard/internal/model"
)

func TestSyncRecordJSONPreservesDeviceAndRepairMetadata(t *testing.T) {
	updatedAt := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	record := model.SyncRecord{
		TokenUsage: model.TokenUsage{
			Source:       "Codex",
			Model:        "gpt-5.5",
			InputTokens:  100,
			OutputTokens: 20,
			UUID:         "codex:1",
		},
		CostUSD:    1.23,
		FilePath:   "/logs.sqlite",
		DeviceID:   "remote-mac",
		Superseded: true,
		UpdatedAt:  updatedAt,
	}

	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var decoded model.SyncRecord
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.DeviceID != "remote-mac" || decoded.TokenUsage.DeviceID != "" {
		t.Fatalf("device_id did not round trip as sync metadata: json=%s decoded=%+v", data, decoded)
	}
	if !decoded.Superseded || !decoded.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("repair sync metadata did not round trip: json=%s decoded=%+v", data, decoded)
	}
}

func TestTokenUsageVariantFieldsJSONRoundTripAndOmitEmpty(t *testing.T) {
	u := model.TokenUsage{
		Source:       "Antigravity",
		Model:        "gemini-3.8-flash",
		RawModel:     "gemini-3.8-flash-n",
		ModelEnum:    "MODEL_PLACEHOLDER_M319",
		InputTokens:  500,
		OutputTokens: 50,
		UUID:         "agy:c1:0",
	}
	data, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	var decoded model.TokenUsage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RawModel != "gemini-3.8-flash-n" || decoded.ModelEnum != "MODEL_PLACEHOLDER_M319" {
		t.Fatalf("expected variant fields to round trip, got %+v (json=%s)", decoded, data)
	}

	plain := model.TokenUsage{
		Source:       "Claude Code",
		Model:        "claude-opus-4-7",
		InputTokens:  100,
		OutputTokens: 10,
		UUID:         "claude:1",
	}
	plainJSON, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(plainJSON, &rawMap); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawMap["raw_model"]; ok {
		t.Fatalf("expected empty raw_model to be omitted from JSON, got %s", plainJSON)
	}
	if _, ok := rawMap["model_enum"]; ok {
		t.Fatalf("expected empty model_enum to be omitted from JSON, got %s", plainJSON)
	}
}

func TestSyncRollupsResponseJSONRoundTrip(t *testing.T) {
	updatedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	resp := model.SyncRollupsResponse{
		Rollups: []model.SyncRollupRecord{
			{
				HourBucket:          "2026-12-01 09",
				DeviceID:            "mac",
				Source:              "Antigravity",
				Model:               "gemini-3.8-flash",
				Project:             "token",
				Events:              12,
				InputTokens:         10000,
				CachedTokens:        4000,
				CacheCreationTokens: 0,
				OutputTokens:        800,
				TimedOutputTokens:   800,
				DurationMS:          4500,
				TimedEvents:         12,
				CostUSD:             0.42,
				UpdatedAt:           updatedAt,
				Superseded:          false,
			},
		},
		NextUpdatedAt: updatedAt,
		NextAfterID:   7,
		HasMore:       true,
		Variants: []model.SyncVariantRollupRecord{
			{
				HourBucket:   "2026-12-01 09",
				DeviceID:     "mac",
				Source:       "Antigravity",
				Model:        "gemini-3.8-flash",
				RawModel:     "gemini-3.8-flash-n",
				ModelEnum:    "MODEL_PLACEHOLDER_M319",
				Events:       12,
				InputTokens:  10000,
				CachedTokens: 4000,
				OutputTokens: 800,
				CostUSD:      0.42,
				LastSeen:     "2026-12-01T09:55:00Z",
				UpdatedAt:    updatedAt,
			},
		},
		VariantNextUpdatedAt: updatedAt,
		VariantNextAfterID:   3,
		VariantHasMore:       false,
	}

	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded model.SyncRollupsResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Rollups) != 1 || decoded.Rollups[0].HourBucket != "2026-12-01 09" || decoded.NextAfterID != 7 || !decoded.HasMore {
		t.Fatalf("unexpected decoded rollups: %+v", decoded)
	}
	if len(decoded.Variants) != 1 || decoded.Variants[0].RawModel != "gemini-3.8-flash-n" || decoded.Variants[0].ModelEnum != "MODEL_PLACEHOLDER_M319" || decoded.VariantNextAfterID != 3 {
		t.Fatalf("unexpected decoded variant rollups: %+v", decoded)
	}
}
