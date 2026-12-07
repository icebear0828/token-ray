package dashboard_test

import (
	"math"
	"testing"
	"time"

	"ai-flight-dashboard/internal/dashboard"
	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/testutil"
)

func TestBuildStatsIncludesCacheHitRates(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:              "Codex",
			Model:               "gpt-5.5",
			Project:             "token",
			InputTokens:         1000,
			CachedTokens:        250,
			CacheCreationTokens: 100,
			OutputTokens:        50,
		},
		1.00,
		now.Add(-10*time.Minute),
		"/codex.sqlite",
		"local",
	); err != nil {
		t.Fatal(err)
	}

	stats, err := dashboard.BuildStats(database, calc, "local", "Codex", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}

	allPeriod := stats.Periods[len(stats.Periods)-1]
	assertApprox(t, stats.Periods[0].CacheHitRate, 25.0)
	assertApprox(t, allPeriod.CacheHitRate, 25.0)
	if len(stats.Sources) != 1 {
		t.Fatalf("expected one source, got %+v", stats.Sources)
	}
	assertApprox(t, stats.Sources[0].CacheHitRate, 25.0)
	if len(stats.Sources[0].Models) != 1 {
		t.Fatalf("expected one model, got %+v", stats.Sources[0].Models)
	}
	assertApprox(t, stats.Sources[0].Models[0].CacheHitRate, 25.0)
	if len(stats.Projects) != 1 {
		t.Fatalf("expected one project, got %+v", stats.Projects)
	}
	assertApprox(t, stats.Projects[0].CacheHitRate, 25.0)
}

func TestBuildStatsExposesTimingCounters(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:            "Claude Code",
			Model:             "claude-opus-4-7",
			Project:           "token",
			InputTokens:       1000,
			OutputTokens:      100,
			DurationMS:        2000,
			TimedOutputTokens: 100,
			UUID:              "timed-1",
		},
		1.00,
		now.Add(-10*time.Minute),
		"/claude.jsonl",
		"local",
	); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:       "Claude Code",
			Model:        "claude-opus-4-7",
			Project:      "token",
			InputTokens:  1000,
			OutputTokens: 50,
			UUID:         "untimed-1",
		},
		1.00,
		now.Add(-9*time.Minute),
		"/claude.jsonl",
		"local",
	); err != nil {
		t.Fatal(err)
	}

	stats, err := dashboard.BuildStats(database, calc, "local", "Claude Code", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}

	allPeriod := stats.Periods[len(stats.Periods)-1]
	if allPeriod.TimedOutputTokens != 100 || allPeriod.DurationMS != 2000 || allPeriod.TimedEvents != 1 {
		t.Fatalf("unexpected period timing: %+v", allPeriod)
	}
	if len(stats.Sources) != 1 || len(stats.Sources[0].Models) != 1 {
		t.Fatalf("expected one source/model, got %+v", stats.Sources)
	}
	modelStats := stats.Sources[0].Models[0]
	if modelStats.TimedOutputTokens != 100 || modelStats.DurationMS != 2000 || modelStats.TimedEvents != 1 {
		t.Fatalf("unexpected model timing: %+v", modelStats)
	}
	if stats.Sources[0].TotalTimedOutput != 100 || stats.Sources[0].TotalDurationMS != 2000 || stats.Sources[0].TotalTimedEvents != 1 {
		t.Fatalf("unexpected source timing: %+v", stats.Sources[0])
	}
	if len(stats.Projects) != 1 || stats.Projects[0].TimedOutputTokens != 100 || stats.Projects[0].DurationMS != 2000 || stats.Projects[0].TimedEvents != 1 {
		t.Fatalf("unexpected project timing: %+v", stats.Projects)
	}
}

func TestBuildStatsSummaryOmitsHeavyDetails(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:       "Codex",
			Model:        "gpt-5.5",
			Project:      "token",
			InputTokens:  1000,
			CachedTokens: 250,
			OutputTokens: 50,
		},
		1.00,
		now.Add(-10*time.Minute),
		"/codex.sqlite",
		"local",
	); err != nil {
		t.Fatal(err)
	}

	summary, err := dashboard.BuildStatsSummary(database, calc, "local", "Codex", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}

	if len(summary.Periods) != 8 {
		t.Fatalf("expected period summary, got %+v", summary.Periods)
	}
	if len(summary.Sources) != 1 {
		t.Fatalf("expected one source total, got %+v", summary.Sources)
	}
	if summary.Sources[0].Name != "Codex" || summary.Sources[0].TotalInput != 1000 || summary.Sources[0].TotalCached != 250 {
		t.Fatalf("unexpected source summary: %+v", summary.Sources[0])
	}
	if len(summary.Sources[0].Models) != 0 {
		t.Fatalf("summary should omit model details, got %+v", summary.Sources[0].Models)
	}
	if len(summary.Projects) != 0 {
		t.Fatalf("summary should omit project details, got %+v", summary.Projects)
	}
	if len(summary.Devices) != 1 || summary.Devices[0].ID != "local" {
		t.Fatalf("expected devices in summary, got %+v", summary.Devices)
	}
}

func TestBuildStatsSummaryIncludesCostIntelligenceCharts(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:              "Codex",
			Model:               "gpt-5.5",
			Project:             "token",
			InputTokens:         1000,
			CachedTokens:        600,
			CacheCreationTokens: 100,
			OutputTokens:        50,
		},
		1.25,
		now,
		"/codex.sqlite",
		"local",
	); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:       "Claude Code",
			Model:        "claude-opus-4-7",
			Project:      "token",
			InputTokens:  2000,
			OutputTokens: 100,
		},
		2.50,
		now,
		"/claude.jsonl",
		"local",
	); err != nil {
		t.Fatal(err)
	}

	summary, err := dashboard.BuildStatsSummary(database, calc, "local", "Codex", "30d", false)
	if err != nil {
		t.Fatal(err)
	}

	if len(summary.Charts.DailyCosts) != 30 {
		t.Fatalf("expected 30 daily cost buckets, got %+v", summary.Charts.DailyCosts)
	}
	if len(summary.Charts.CalendarHeatmap) != 30 {
		t.Fatalf("expected 30 heatmap buckets, got %+v", summary.Charts.CalendarHeatmap)
	}
	today := now.Format("2006-01-02")
	var todayDailyCost *model.DailyCostBucket
	for i := range summary.Charts.DailyCosts {
		if summary.Charts.DailyCosts[i].Date == today {
			todayDailyCost = &summary.Charts.DailyCosts[i]
			break
		}
	}
	if todayDailyCost == nil || todayDailyCost.Cost != 1.25 {
		t.Fatalf("expected today Codex cost 1.25, got %+v", todayDailyCost)
	}
	var todayHeatmap *model.CalendarHeatmapBucket
	for i := range summary.Charts.CalendarHeatmap {
		if summary.Charts.CalendarHeatmap[i].Date == today {
			todayHeatmap = &summary.Charts.CalendarHeatmap[i]
			break
		}
	}
	if todayHeatmap == nil || todayHeatmap.Tokens != 1050 || todayHeatmap.Events != 1 || todayHeatmap.Cost != 1.25 {
		t.Fatalf("expected today Codex heatmap bucket, got %+v", todayHeatmap)
	}
	if len(summary.Charts.ToolShare) != 2 {
		t.Fatalf("expected 2 tool share buckets, got %+v", summary.Charts.ToolShare)
	}
	if summary.Charts.ToolShare[0].Source != "Claude Code" || summary.Charts.ToolShare[0].Tokens != 2100 {
		t.Fatalf("expected Claude Code as first tool share, got %+v", summary.Charts.ToolShare[0])
	}
	if summary.Charts.ToolShare[1].Source != "Codex" || summary.Charts.ToolShare[1].Tokens != 1050 {
		t.Fatalf("expected Codex as second tool share, got %+v", summary.Charts.ToolShare[1])
	}
}

func TestBuildStatsDetailsOmitsSummaryData(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{
			Source:       "Codex",
			Model:        "gpt-5.5",
			Project:      "token",
			InputTokens:  1000,
			CachedTokens: 250,
			OutputTokens: 50,
		},
		1.00,
		now.Add(-10*time.Minute),
		"/codex.sqlite",
		"local",
	); err != nil {
		t.Fatal(err)
	}

	details, err := dashboard.BuildStatsDetails(database, calc, "local", "Codex", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}

	if len(details.Periods) != 0 || len(details.Devices) != 0 {
		t.Fatalf("details should omit period/device summary data, got periods=%+v devices=%+v", details.Periods, details.Devices)
	}
	if len(details.Charts.DailyCosts) != 0 || len(details.Charts.CalendarHeatmap) != 0 || len(details.Charts.ToolShare) != 0 {
		t.Fatalf("details should omit cost intelligence charts, got %+v", details.Charts)
	}
	if len(details.Sources) != 1 || len(details.Sources[0].Models) != 1 {
		t.Fatalf("expected source model details, got %+v", details.Sources)
	}
	if len(details.Projects) != 1 || details.Projects[0].Project != "token" {
		t.Fatalf("expected project details, got %+v", details.Projects)
	}
}

func TestBuildTokenSummaryIncludesPerSourceBreakdown(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()

	now := time.Now().UTC()
	for _, row := range []struct {
		usage  model.TokenUsage
		cost   float64
		device string
	}{
		{
			usage:  model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", InputTokens: 1000, OutputTokens: 200},
			cost:   1.20,
			device: "remote",
		},
		{
			usage:  model.TokenUsage{Source: "Codex", Model: "gpt-5.5", InputTokens: 3000, OutputTokens: 400},
			cost:   3.40,
			device: "remote",
		},
		{
			usage:  model.TokenUsage{Source: "Gemini CLI", Model: "gemini-2.5-pro", InputTokens: 5000, OutputTokens: 600},
			cost:   5.60,
			device: "other",
		},
	} {
		if err := database.InsertUsageWithTime(row.usage, row.cost, now, "/session.jsonl", row.device); err != nil {
			t.Fatal(err)
		}
	}

	summary, err := dashboard.BuildTokenSummary(database, "remote")
	if err != nil {
		t.Fatal(err)
	}

	if summary.TokensTotal != 4600 || summary.Tokens24h != 4600 || summary.CostTotal != 4.60 {
		t.Fatalf("unexpected total summary: %+v", summary)
	}
	if len(summary.Sources) != 2 {
		t.Fatalf("expected two remote source summaries, got %+v", summary.Sources)
	}
	if summary.Sources[0].Source != "Claude Code" || summary.Sources[0].TokensTotal != 1200 {
		t.Fatalf("unexpected first source summary: %+v", summary.Sources)
	}
	if summary.Sources[1].Source != "Codex" || summary.Sources[1].TokensTotal != 3400 {
		t.Fatalf("unexpected second source summary: %+v", summary.Sources)
	}
}

func assertApprox(t *testing.T, got float64, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.001 {
		t.Fatalf("expected %.3f, got %.3f", want, got)
	}
}

func TestBuildStatsAttachesScopedAntigravityModelVariantsAcrossHotAndCold(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	oldTS := now.Add(-72 * time.Hour)
	hotTS := now.Add(-30 * time.Minute)

	// Cold Antigravity variant
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('agy:c1:1', ?, ?, 'Antigravity', 'gemini-3.8-flash', 'gemini-3.8-flash-n', 'MODEL_PLACEHOLDER_M319', 'proj', 2000, 1000, 0, 200, 0.40, 'agy-db://c1', 'local', 0)`,
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}
	// Hot Antigravity variant
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319",
		Project: "proj", InputTokens: 1000, CachedTokens: 500, OutputTokens: 100, UUID: "agy:c2:1",
	}, 0.20, hotTS, "agy-db://c2", "local"); err != nil {
		t.Fatal(err)
	}
	// Non-Antigravity model (must NOT have variants)
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Claude Code", Model: "claude-opus-4-7", Project: "proj",
		InputTokens: 500, OutputTokens: 50, UUID: "claude:1",
	}, 1.00, hotTS, "/claude.jsonl", "local"); err != nil {
		t.Fatal(err)
	}

	if _, err := database.ArchiveColdUsage(now.Add(-48 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	// ALL window should merge cold + hot variants (2 events, 3000 input, $0.60).
	full, err := dashboard.BuildStats(database, calc, "local", "", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}
	var agyModel, claudeModel *model.ModelStats
	for i := range full.Sources {
		for j := range full.Sources[i].Models {
			m := &full.Sources[i].Models[j]
			if full.Sources[i].Name == "Antigravity" && m.Model == "gemini-3.8-flash" {
				agyModel = m
			}
			if full.Sources[i].Name == "Claude Code" && m.Model == "claude-opus-4-7" {
				claudeModel = m
			}
		}
	}
	if agyModel == nil || len(agyModel.Variants) != 1 {
		t.Fatalf("expected 1 Antigravity variant in ALL stats, got %+v", agyModel)
	}
	v := agyModel.Variants[0]
	if v.RawModel != "gemini-3.8-flash-n" || v.ModelEnum != "MODEL_PLACEHOLDER_M319" || v.Events != 2 || v.InputTokens != 3000 || math.Abs(v.CostUSD-0.60) > 1e-9 {
		t.Fatalf("unexpected merged ALL variant: %+v", v)
	}
	if claudeModel == nil || len(claudeModel.Variants) != 0 {
		t.Fatalf("expected no variants on Claude Code model, got %+v", claudeModel)
	}

	// 1h details window should only include the hot event (1 event, 1000 input, $0.20).
	details1h, err := dashboard.BuildStatsDetails(database, calc, "local", "Antigravity", "1h", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(details1h.Sources) != 1 || len(details1h.Sources[0].Models) != 1 || len(details1h.Sources[0].Models[0].Variants) != 1 {
		t.Fatalf("expected 1h details variant, got %+v", details1h.Sources)
	}
	v1h := details1h.Sources[0].Models[0].Variants[0]
	if v1h.Events != 1 || v1h.InputTokens != 1000 || math.Abs(v1h.CostUSD-0.20) > 1e-9 {
		t.Fatalf("unexpected 1h scoped variant: %+v", v1h)
	}
}
