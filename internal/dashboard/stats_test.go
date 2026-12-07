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

func TestBuildStatsFiltersAntigravityEffortOnlyAndEmptyVariants(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	now := time.Now().UTC()
	oldTS := now.Add(-72 * time.Hour)
	hotTS := now.Add(-15 * time.Minute)

	insertAgy := func(uuid, modelName, rawModel, modelEnum string, in, out int, cost float64, ts time.Time) {
		t.Helper()
		if err := database.RawExec(
			`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
			 VALUES (?, ?, ?, 'Antigravity', ?, ?, ?, 'proj', ?, 0, 0, ?, ?, 'agy-db://c', 'local', 0)`,
			uuid,
			ts.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			ts.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			modelName, rawModel, modelEnum, in, out, cost,
		); err != nil {
			t.Fatal(err)
		}
	}

	// Effort-enum-only models -> MUST return NO variants (nil).
	insertAgy("neon-1", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M535", 1000, 100, 0.50, oldTS)
	insertAgy("neon-2", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M532", 2000, 200, 1.00, oldTS.Add(5*time.Minute))
	insertAgy("neon-3", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M533", 500, 50, 0.25, hotTS)

	insertAgy("carb-1", "gemini-4-carbon", "gemini-4-carbon", "MODEL_PLACEHOLDER_M427", 800, 80, 0.40, oldTS)
	insertAgy("carb-2", "gemini-4-carbon", "gemini-4-carbon", "MODEL_PLACEHOLDER_M437", 900, 90, 0.45, hotTS)

	// Effort/thinking-suffix-only raw_models -> MUST return NO variants (nil).
	insertAgy("opus55-1", "claude-opus-5-5", "claude-opus-5-5-high", "MODEL_PLACEHOLDER_M402", 1500, 150, 1.50, oldTS)
	insertAgy("sonnet55-1", "claude-sonnet-5-5", "claude-sonnet-5-5-medium", "MODEL_PLACEHOLDER_M404", 1200, 120, 0.60, hotTS)
	insertAgy("opus46-1", "claude-opus-4-6", "claude-opus-4-6-thinking", "MODEL_PLACEHOLDER_M399", 1100, 110, 1.10, hotTS)

	// Genuine variant model: gemini-3.8-flash has empty raw_model (excluded), -n across M319+M318 (merged), and base (M300).
	insertAgy("flash-empty", "gemini-3.8-flash", "", "MODEL_PLACEHOLDER_M318", 9000, 900, 9.00, oldTS)
	insertAgy("flash-n-1", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M319", 1000, 100, 0.20, oldTS)
	insertAgy("flash-n-2", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M318", 1500, 150, 0.30, hotTS)
	insertAgy("flash-base", "gemini-3.8-flash", "gemini-3.8-flash", "MODEL_PLACEHOLDER_M300", 700, 70, 0.14, hotTS)

	// Genuine worker alias model: gemini-4-hydrogen has base (M528+M525) + gemini-flash-worker-agy (M669+M526).
	insertAgy("h-base-1", "gemini-4-hydrogen", "gemini-4-hydrogen", "MODEL_PLACEHOLDER_M528", 400, 40, 0.08, oldTS)
	insertAgy("h-base-2", "gemini-4-hydrogen", "gemini-4-hydrogen", "MODEL_PLACEHOLDER_M525", 600, 60, 0.12, hotTS)
	insertAgy("h-work-1", "gemini-4-hydrogen", "gemini-flash-worker-agy", "MODEL_PLACEHOLDER_M669", 300, 30, 0.06, oldTS)
	insertAgy("h-work-2", "gemini-4-hydrogen", "gemini-flash-worker-agy", "MODEL_PLACEHOLDER_M526", 500, 50, 0.10, hotTS)

	// Genuine alias model: orchestrator -> gemini-pro-orchestrator-neon.
	insertAgy("orch-1", "orchestrator", "gemini-pro-orchestrator-neon", "MODEL_PLACEHOLDER_M537", 500, 50, 0.10, hotTS)

	if _, err := database.ArchiveColdUsage(now.Add(-48 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	modelsByName := func(resp *model.StatsResponse) map[string]model.ModelStats {
		out := make(map[string]model.ModelStats)
		for _, s := range resp.Sources {
			if s.Name == "Antigravity" {
				for _, m := range s.Models {
					out[m.Model] = m
				}
			}
		}
		return out
	}

	for _, mode := range []string{"full", "details"} {
		var resp *model.StatsResponse
		var err error
		if mode == "full" {
			resp, err = dashboard.BuildStats(database, calc, "local", "Antigravity", "ALL", false)
		} else {
			resp, err = dashboard.BuildStatsDetails(database, calc, "local", "Antigravity", "ALL", false)
		}
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		got := modelsByName(resp)

		for _, noVariantModel := range []string{
			"gemini-4-neon",
			"gemini-4-carbon",
			"claude-opus-5-5",
			"claude-sonnet-5-5",
			"claude-opus-4-6",
		} {
			m, ok := got[noVariantModel]
			if !ok {
				t.Fatalf("%s: missing expected model %s", mode, noVariantModel)
			}
			if m.Variants != nil {
				t.Fatalf("%s: expected NO variants (nil) for %s, got %+v", mode, noVariantModel, m.Variants)
			}
		}

		// gemini-3.8-flash: 2 merged variants [gemini-3.8-flash-n, gemini-3.8-flash], no empty raw_model.
		flash := got["gemini-3.8-flash"]
		if len(flash.Variants) != 2 {
			t.Fatalf("%s: expected 2 variants for gemini-3.8-flash, got %+v", mode, flash.Variants)
		}
		if flash.Variants[0].RawModel != "gemini-3.8-flash-n" || flash.Variants[0].ModelEnum != "" || flash.Variants[0].Events != 2 || flash.Variants[0].InputTokens != 2500 {
			t.Fatalf("%s: unexpected flash variant[0]: %+v", mode, flash.Variants[0])
		}
		if flash.Variants[1].RawModel != "gemini-3.8-flash" || flash.Variants[1].ModelEnum != "MODEL_PLACEHOLDER_M300" || flash.Variants[1].Events != 1 || flash.Variants[1].InputTokens != 700 {
			t.Fatalf("%s: unexpected flash variant[1]: %+v", mode, flash.Variants[1])
		}

		// gemini-4-hydrogen: 2 merged variants (both ModelEnum == "").
		hydro := got["gemini-4-hydrogen"]
		if len(hydro.Variants) != 2 {
			t.Fatalf("%s: expected 2 variants for gemini-4-hydrogen, got %+v", mode, hydro.Variants)
		}
		for _, v := range hydro.Variants {
			if v.ModelEnum != "" || v.Events != 2 {
				t.Fatalf("%s: expected merged hydrogen variant with empty enum & 2 events, got %+v", mode, v)
			}
		}

		// orchestrator: 1 genuine alias variant keeping single enum.
		orch := got["orchestrator"]
		if len(orch.Variants) != 1 || orch.Variants[0].RawModel != "gemini-pro-orchestrator-neon" || orch.Variants[0].ModelEnum != "MODEL_PLACEHOLDER_M537" {
			t.Fatalf("%s: unexpected orchestrator variants: %+v", mode, orch.Variants)
		}
	}

	// Adding a genuine future variant (gemini-4-neon-a) must immediately surface variants for gemini-4-neon!
	insertAgy("neon-a-1", "gemini-4-neon", "gemini-4-neon-a", "MODEL_PLACEHOLDER_M599", 600, 60, 0.30, hotTS.Add(time.Minute))

	afterResp, err := dashboard.BuildStats(database, calc, "local", "Antigravity", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}
	neonAfter := modelsByName(afterResp)["gemini-4-neon"]
	if len(neonAfter.Variants) != 2 {
		t.Fatalf("expected gemini-4-neon to surface 2 variants once gemini-4-neon-a exists, got %+v", neonAfter.Variants)
	}
	if neonAfter.Variants[0].RawModel != "gemini-4-neon" || neonAfter.Variants[0].Events != 3 || neonAfter.Variants[0].ModelEnum != "" {
		t.Fatalf("unexpected neon base variant after adding -a: %+v", neonAfter.Variants[0])
	}
	if neonAfter.Variants[1].RawModel != "gemini-4-neon-a" || neonAfter.Variants[1].Events != 1 || neonAfter.Variants[1].ModelEnum != "MODEL_PLACEHOLDER_M599" {
		t.Fatalf("unexpected neon-a variant: %+v", neonAfter.Variants[1])
	}
}

func TestBuildStatsCalendarHeatmapFollowsAllPeriodsAndTotalsParity(t *testing.T) {
	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	// Empty DB + ALL period should fill 30 empty days ending today so UI renders cleanly.
	emptyAll, err := dashboard.BuildStatsSummary(database, calc, "local", "", "ALL", false)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Format("2006-01-02")
	if len(emptyAll.Charts.CalendarHeatmap) != 30 {
		t.Fatalf("expected 30 empty heatmap days for empty DB ALL, got %d", len(emptyAll.Charts.CalendarHeatmap))
	}
	if emptyAll.Charts.CalendarHeatmap[len(emptyAll.Charts.CalendarHeatmap)-1].Date != today {
		t.Fatalf("expected empty ALL heatmap to end on %s, got %s", today, emptyAll.Charts.CalendarHeatmap[len(emptyAll.Charts.CalendarHeatmap)-1].Date)
	}

	now := time.Now().UTC()
	todayMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	type seed struct {
		uuid   string
		source string
		at     time.Time
		tokens int // input = tokens, output = 0
		cost   float64
	}
	seeds := []seed{
		{"e-1h", "Codex", now.Add(-20 * time.Minute), 100, 0.10},
		{"e-24h", "Codex", now.Add(-5 * time.Hour), 200, 0.20},
		{"e-7d", "Codex", todayMidnight.AddDate(0, 0, -3).Add(12 * time.Hour), 300, 0.30},
		{"e-30d", "Codex", todayMidnight.AddDate(0, 0, -20).Add(12 * time.Hour), 400, 0.40},
		{"e-3mo", "Codex", todayMidnight.AddDate(0, 0, -60).Add(12 * time.Hour), 500, 0.50},
		{"e-6mo", "Codex", todayMidnight.AddDate(0, 0, -120).Add(12 * time.Hour), 600, 0.60},
		{"e-1y", "Codex", todayMidnight.AddDate(0, 0, -250).Add(12 * time.Hour), 700, 0.70},
		{"e-all", "Codex", todayMidnight.AddDate(0, 0, -420).Add(12 * time.Hour), 800, 0.80},
		{"other-src", "Claude Code", todayMidnight.AddDate(0, 0, -2).Add(12 * time.Hour), 900, 0.90},
	}
	for _, s := range seeds {
		if err := database.RawExec(
			`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
			 VALUES (?, ?, ?, ?, 'm', 'p', ?, 0, 0, 0, ?, '/f.jsonl', 'local', 0)`,
			s.uuid,
			s.at.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			s.at.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			s.source, s.tokens, s.cost,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.ArchiveColdUsage(now.Add(-48 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	expected1hDays := 1
	if now.Add(-time.Hour).Format("2006-01-02") != today {
		expected1hDays = 2
	}

	checks := []struct {
		period     string
		wantDays   int
		wantEvents int
		wantTokens int
		wantCost   float64
	}{
		{"1h", expected1hDays, 1, 100, 0.10},
		{"24h", 2, 2, 300, 0.30},
		{"7d", 7, 3, 600, 0.60},
		{"30d", 30, 4, 1000, 1.00},
		{"3mo", 90, 5, 1500, 1.50},
		{"6mo", 180, 6, 2100, 2.10},
		{"1y", 365, 7, 2800, 2.80},
		{"ALL", 421, 8, 3600, 3.60},
	}

	sumHeatmap := func(hm []model.CalendarHeatmapBucket) (events, tokens int, cost float64) {
		for _, b := range hm {
			events += b.Events
			tokens += b.Tokens
			cost += b.Cost
		}
		return events, tokens, cost
	}

	for _, tc := range checks {
		for _, mode := range []string{"summary", "full"} {
			var resp *model.StatsResponse
			if mode == "summary" {
				resp, err = dashboard.BuildStatsSummary(database, calc, "local", "Codex", tc.period, false)
			} else {
				resp, err = dashboard.BuildStats(database, calc, "local", "Codex", tc.period, false)
			}
			if err != nil {
				t.Fatalf("%s(%s): %v", mode, tc.period, err)
			}
			hm := resp.Charts.CalendarHeatmap
			if len(hm) != tc.wantDays {
				t.Fatalf("%s(%s): expected %d heatmap days, got %d", mode, tc.period, tc.wantDays, len(hm))
			}
			if hm[len(hm)-1].Date != today {
				t.Fatalf("%s(%s): expected last heatmap date %s, got %s", mode, tc.period, today, hm[len(hm)-1].Date)
			}
			// Verify continuous day-by-day sequence without gaps.
			for i := 1; i < len(hm); i++ {
				prev, _ := time.Parse("2006-01-02", hm[i-1].Date)
				curr, _ := time.Parse("2006-01-02", hm[i].Date)
				if !curr.Equal(prev.AddDate(0, 0, 1)) {
					t.Fatalf("%s(%s): non-contiguous heatmap dates %s -> %s", mode, tc.period, hm[i-1].Date, hm[i].Date)
				}
			}
			ev, tok, cost := sumHeatmap(hm)
			if ev != tc.wantEvents || tok != tc.wantTokens || math.Abs(cost-tc.wantCost) > 1e-9 {
				t.Fatalf("%s(%s): heatmap totals mismatch: got (ev=%d tok=%d cost=%.2f), want (ev=%d tok=%d cost=%.2f)",
					mode, tc.period, ev, tok, cost, tc.wantEvents, tc.wantTokens, tc.wantCost)
			}
		}
	}
}
