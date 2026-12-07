package db_test

import (
	"bytes"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
)

func TestTieredStorageArchiveColdUsagePreservesAllQueries(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tiered.db")
	database, err := db.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// Fixed reference timestamp with non-hour-aligned minutes so partial-hour boundaries are tested.
	now := time.Date(2026, 12, 7, 15, 35, 0, 0, time.UTC)
	cutoff := now.Add(-48 * time.Hour) // 2026-12-05 15:35Z -> cutoffHour = 2026-12-05 15

	insertAt := func(u model.TokenUsage, cost float64, logTS, updatedAt time.Time, filePath, dev string, superseded int) {
		t.Helper()
		if err := database.RawExec(
			`INSERT INTO usage_records (
				uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project,
				input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
				duration_ms, timed_output_tokens, cost_usd, file_path, device_id, superseded
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			u.UUID,
			logTS.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			updatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			u.Source, u.Model, u.RawModel, u.ModelEnum, u.Project,
			u.InputTokens, u.CachedTokens, u.CacheCreationTokens, u.OutputTokens,
			u.DurationMS, u.TimedOutputTokens, cost, filePath, dev, superseded,
		); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Cold rows (>48h old in both log_timestamp and updated_at)
	old1 := now.Add(-10 * 24 * time.Hour) // 10d ago
	old2 := now.Add(-5 * 24 * time.Hour)  // 5d ago
	old3 := now.Add(-72 * time.Hour)      // 3d ago

	insertAt(model.TokenUsage{
		Source: "Claude Code", Model: "claude-opus-4-7", Project: "alpha",
		InputTokens: 1000, CachedTokens: 400, CacheCreationTokens: 100, OutputTokens: 200,
		DurationMS: 2000, TimedOutputTokens: 180, UUID: "c-old-1",
	}, 1.50, old1, old1, "/a.jsonl", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Claude Code", Model: "claude-opus-4-7", Project: "alpha",
		InputTokens: 500, CachedTokens: 100, CacheCreationTokens: 50, OutputTokens: 100,
		DurationMS: 0, TimedOutputTokens: 0, UUID: "c-old-2",
	}, 0.75, old1.Add(5*time.Minute), old1.Add(5*time.Minute), "/a.jsonl", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319", Project: "beta",
		InputTokens: 2000, CachedTokens: 1000, OutputTokens: 300,
		DurationMS: 1200, TimedOutputTokens: 300, UUID: "agy:c1:1",
	}, 0.40, old2, old2, "agy-db://c1", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-4-neon", RawModel: "gemini-4-neon", ModelEnum: "MODEL_PLACEHOLDER_M535", Project: "beta",
		InputTokens: 3000, CachedTokens: 1500, OutputTokens: 400,
		DurationMS: 1500, TimedOutputTokens: 400, UUID: "agy:c2:1",
	}, 0.80, old3, old3, "agy-db://c2", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-4-neon", RawModel: "gemini-4-neon", ModelEnum: "MODEL_PLACEHOLDER_M532", Project: "beta",
		InputTokens: 1500, CachedTokens: 500, OutputTokens: 200,
		DurationMS: 800, TimedOutputTokens: 200, UUID: "agy:c2:2",
	}, 0.45, old3.Add(10*time.Minute), old3.Add(10*time.Minute), "agy-db://c2", "linux", 0)

	// Old superseded row (should be purged from usage_records)
	insertAt(model.TokenUsage{
		Source: "Gemini CLI", Model: "gemini-2.5-pro", Project: "legacy",
		InputTokens: 9999, OutputTokens: 999, UUID: "sup-old-1",
	}, 99.0, old1, old1, "/sup.jsonl", "mac", 1)

	// Recently-updated old row (log_timestamp > 48h old, updated_at < 1h old -> must STAY hot!)
	insertAt(model.TokenUsage{
		Source: "Gemini CLI", Model: "gemini-2.5-pro", Project: "gamma",
		InputTokens: 600, CachedTokens: 200, OutputTokens: 80, UUID: "recent-update-old-ts",
	}, 0.30, old2, now.Add(-30*time.Minute), "/g.jsonl", "mac", 0)

	// Recent superseded tombstone (updated_at < 1h old -> must STAY in usage_records for LAN sync!)
	insertAt(model.TokenUsage{
		Source: "Gemini CLI", Model: "gemini-2.5-pro", Project: "legacy",
		InputTokens: 888, OutputTokens: 88, UUID: "sup-recent-1",
	}, 8.88, old2, now.Add(-20*time.Minute), "/sup2.jsonl", "mac", 1)

	// 2. Hot rows (<48h old)
	hot24 := now.Add(-12 * time.Hour)
	hot1 := now.Add(-20 * time.Minute)
	insertAt(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319", Project: "beta",
		InputTokens: 4000, CachedTokens: 2000, OutputTokens: 500,
		DurationMS: 1000, TimedOutputTokens: 500, UUID: "agy:c3:1",
	}, 0.90, hot24, hot24, "agy-db://c3", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash", ModelEnum: "MODEL_PLACEHOLDER_M300", Project: "beta",
		InputTokens: 1000, CachedTokens: 500, OutputTokens: 100,
		DurationMS: 500, TimedOutputTokens: 100, UUID: "agy:c3:2",
	}, 0.20, hot1, hot1, "agy-db://c3", "mac", 0)

	insertAt(model.TokenUsage{
		Source: "Claude Code", Model: "claude-opus-4-7", Project: "alpha",
		InputTokens: 800, CachedTokens: 200, CacheCreationTokens: 40, OutputTokens: 120,
		DurationMS: 900, TimedOutputTokens: 120, UUID: "c-hot-1",
	}, 1.10, hot1, hot1, "/hot.jsonl", "mac", 0)

	// Capture baseline BEFORE archive.
	windows := []db.PeriodStatsWindow{
		{Label: "1h", Since: now.Add(-1 * time.Hour)},
		{Label: "24h", Since: now.Add(-24 * time.Hour)},
		{Label: "7d", Since: now.Add(-7 * 24 * time.Hour)},
		{Label: "30d", Since: now.Add(-30 * 24 * time.Hour)},
		{Label: "ALL"},
	}
	beforePeriods, err := database.QueryPeriodStatsBuckets(windows, "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeStatsAll, err := database.QueryStatsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeStats30d, err := database.QueryStatsSince(now.Add(-30*24*time.Hour), "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeProjectsAll, err := database.QueryProjectStatsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeVariantsAll, err := database.QueryModelVariantsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeVariants24h, err := database.QueryModelVariantsSince(now.Add(-24*time.Hour), "", "")
	if err != nil {
		t.Fatal(err)
	}
	beforeDevices, err := database.QueryDeviceSummaries()
	if err != nil {
		t.Fatal(err)
	}
	beforeDaily, err := database.QueryDailyCostBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		db.BucketDaily, "", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	beforeHeatmap, err := database.QueryCalendarHeatmapBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		"", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	beforeToolShare, err := database.QueryToolShareBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		"", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	beforeTokenSummary, err := database.QueryTokenSourceSummaries(now.Add(-24*time.Hour), "mac")
	if err != nil {
		t.Fatal(err)
	}
	beforeUsageRecs, err := database.QueryUsageRecords(time.Time{}, "")
	if err != nil {
		t.Fatal(err)
	}

	// Execute ArchiveColdUsage!
	res, err := database.ArchiveColdUsage(cutoff)
	if err != nil {
		t.Fatalf("ArchiveColdUsage failed: %v", err)
	}
	if res.ArchivedRows != 5 {
		t.Fatalf("expected 5 archived active rows, got %+v", res)
	}
	if res.PurgedSuperseded != 1 {
		t.Fatalf("expected 1 purged stale superseded row, got %+v", res)
	}

	// Idempotent second call must archive 0 rows.
	res2, err := database.ArchiveColdUsage(cutoff)
	if err != nil {
		t.Fatalf("second ArchiveColdUsage failed: %v", err)
	}
	if res2.ArchivedRows != 0 || res2.PurgedSuperseded != 0 {
		t.Fatalf("expected second archive pass to be no-op, got %+v", res2)
	}

	// Verify hot table retained ONLY: 3 hot rows + 1 recently-updated old row + 1 recent superseded row = 5 rows.
	rawCheck, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawCheck.Close()
	var remainingHot int
	if err := rawCheck.QueryRow("SELECT COUNT(*) FROM usage_records").Scan(&remainingHot); err != nil {
		t.Fatal(err)
	}
	if remainingHot != 5 {
		t.Fatalf("expected 5 remaining hot rows (3 hot + 1 recently updated + 1 recent superseded), got %d", remainingHot)
	}

	// Verify /api/sync/pull ONLY serves hot usage_records (no archived rows!).
	syncRecs, err := database.QuerySyncRecordsSince(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(syncRecs) != 5 {
		t.Fatalf("expected sync pull to return only 5 hot records, got %d", len(syncRecs))
	}

	// Verify ALL queries match pre-archive baseline!
	afterPeriods, err := database.QueryPeriodStatsBuckets(windows, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := range beforePeriods {
		b, a := beforePeriods[i], afterPeriods[i]
		if b.Label != a.Label || math.Abs(b.Cost-a.Cost) > 1e-9 ||
			b.InputTokens != a.InputTokens || b.CachedTokens != a.CachedTokens ||
			b.CacheCreationTokens != a.CacheCreationTokens || b.OutputTokens != a.OutputTokens ||
			b.TimedOutputTokens != a.TimedOutputTokens || b.DurationMS != a.DurationMS || b.TimedEvents != a.TimedEvents {
			t.Fatalf("period bucket %s mismatch after archive:\nbefore=%+v\nafter =%+v", b.Label, b, a)
		}
	}

	// Also verify QueryPeriodStatsSince agrees with QueryPeriodStatsBuckets after archive!
	for _, w := range windows {
		if w.Since.IsZero() {
			continue
		}
		c, in, ca, cc, out, err := database.QueryPeriodStatsSince(w.Since, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var matched db.PeriodStatsBucket
		for _, p := range afterPeriods {
			if p.Label == w.Label {
				matched = p
				break
			}
		}
		if math.Abs(c-matched.Cost) > 1e-9 || in != matched.InputTokens || ca != matched.CachedTokens || cc != matched.CacheCreationTokens || out != matched.OutputTokens {
			t.Fatalf("QueryPeriodStatsSince(%s) mismatch with buckets: since=(%f,%d,%d,%d,%d) bucket=%+v", w.Label, c, in, ca, cc, out, matched)
		}
	}

	afterStatsAll, err := database.QueryStatsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertModelStatsEqual(t, "ALL", beforeStatsAll, afterStatsAll)

	afterStats30d, err := database.QueryStatsSince(now.Add(-30*24*time.Hour), "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertModelStatsEqual(t, "30d", beforeStats30d, afterStats30d)

	afterProjectsAll, err := database.QueryProjectStatsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeProjectsAll) != len(afterProjectsAll) {
		t.Fatalf("projects count mismatch: before=%+v after=%+v", beforeProjectsAll, afterProjectsAll)
	}
	for i := range beforeProjectsAll {
		b, a := beforeProjectsAll[i], afterProjectsAll[i]
		if b.Project != a.Project || b.Events != a.Events || b.InputTokens != a.InputTokens ||
			b.CachedTokens != a.CachedTokens || b.CacheCreationTokens != a.CacheCreationTokens ||
			b.OutputTokens != a.OutputTokens || b.TimedOutputTokens != a.TimedOutputTokens ||
			b.DurationMS != a.DurationMS || b.TimedEvents != a.TimedEvents || math.Abs(b.TotalCost-a.TotalCost) > 1e-9 {
			t.Fatalf("project mismatch at %d:\nbefore=%+v\nafter =%+v", i, b, a)
		}
	}

	// Verify variants match across ALL and 24h (hot+cold merge & hot-only)!
	afterVariantsAll, err := database.QueryModelVariantsSince(time.Time{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertVariantsMapEqual(t, "ALL", beforeVariantsAll, afterVariantsAll)

	afterVariants24h, err := database.QueryModelVariantsSince(now.Add(-24*time.Hour), "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertVariantsMapEqual(t, "24h", beforeVariants24h, afterVariants24h)

	// Specifically assert Antigravity variants exist and Claude Code has NO variants!
	flashKey := db.ModelVariantKey{Source: "Antigravity", Model: "gemini-3.8-flash"}
	if len(afterVariantsAll[flashKey]) != 2 {
		t.Fatalf("expected 2 variants for gemini-3.8-flash, got %+v", afterVariantsAll[flashKey])
	}
	// gemini-3.8-flash-n merged 1 cold event (2000 in, 0.40) + 1 hot event (4000 in, 0.90) = 2 events, 6000 in, 1.30
	foundFlashN := false
	for _, v := range afterVariantsAll[flashKey] {
		if v.RawModel == "gemini-3.8-flash-n" {
			foundFlashN = true
			if v.Events != 2 || v.InputTokens != 6000 || v.CachedTokens != 3000 || v.OutputTokens != 800 || math.Abs(v.CostUSD-1.30) > 1e-9 || v.ModelEnum != "MODEL_PLACEHOLDER_M319" {
				t.Fatalf("unexpected merged gemini-3.8-flash-n variant: %+v", v)
			}
			if v.LastSeen != hot24.UTC().Format(time.RFC3339) {
				t.Fatalf("expected merged last_seen=%s, got %s", hot24.UTC().Format(time.RFC3339), v.LastSeen)
			}
		}
	}
	if !foundFlashN {
		t.Fatalf("missing gemini-3.8-flash-n variant: %+v", afterVariantsAll[flashKey])
	}
	if _, hasClaude := afterVariantsAll[db.ModelVariantKey{Source: "Claude Code", Model: "claude-opus-4-7"}]; hasClaude {
		t.Fatalf("non-Antigravity model must not have variants: %+v", afterVariantsAll)
	}
	neonKey := db.ModelVariantKey{Source: "Antigravity", Model: "gemini-4-neon"}
	if len(afterVariantsAll[neonKey]) != 1 {
		t.Fatalf("expected gemini-4-neon M535+M532 to collapse into 1 raw_model entry, got %+v", afterVariantsAll[neonKey])
	}
	neonVar := afterVariantsAll[neonKey][0]
	if neonVar.RawModel != "gemini-4-neon" || neonVar.ModelEnum != "" || neonVar.Events != 2 || neonVar.InputTokens != 4500 || neonVar.CachedTokens != 2000 || neonVar.OutputTokens != 600 || math.Abs(neonVar.CostUSD-1.25) > 1e-9 {
		t.Fatalf("unexpected collapsed gemini-4-neon variant: %+v", neonVar)
	}

	// Verify charts match!
	afterDaily, err := database.QueryDailyCostBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		db.BucketDaily, "", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeDaily) != len(afterDaily) {
		t.Fatalf("daily buckets len mismatch: before=%+v after=%+v", beforeDaily, afterDaily)
	}
	for i := range beforeDaily {
		if beforeDaily[i].Date != afterDaily[i].Date || beforeDaily[i].Tokens != afterDaily[i].Tokens || math.Abs(beforeDaily[i].Cost-afterDaily[i].Cost) > 1e-9 {
			t.Fatalf("daily bucket %d mismatch: before=%+v after=%+v", i, beforeDaily[i], afterDaily[i])
		}
	}

	afterHeatmap, err := database.QueryCalendarHeatmapBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		"", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeHeatmap) != len(afterHeatmap) {
		t.Fatalf("heatmap len mismatch: before=%+v after=%+v", beforeHeatmap, afterHeatmap)
	}
	for i := range beforeHeatmap {
		if beforeHeatmap[i].Date != afterHeatmap[i].Date || beforeHeatmap[i].Tokens != afterHeatmap[i].Tokens || beforeHeatmap[i].Events != afterHeatmap[i].Events || math.Abs(beforeHeatmap[i].Cost-afterHeatmap[i].Cost) > 1e-9 {
			t.Fatalf("heatmap %d mismatch: before=%+v after=%+v", i, beforeHeatmap[i], afterHeatmap[i])
		}
	}

	afterToolShare, err := database.QueryToolShareBuckets(
		time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC),
		"", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeToolShare) != len(afterToolShare) {
		t.Fatalf("tool share len mismatch: before=%+v after=%+v", beforeToolShare, afterToolShare)
	}
	for i := range beforeToolShare {
		if beforeToolShare[i].Source != afterToolShare[i].Source || beforeToolShare[i].Tokens != afterToolShare[i].Tokens || beforeToolShare[i].Events != afterToolShare[i].Events || math.Abs(beforeToolShare[i].TotalCost-afterToolShare[i].TotalCost) > 1e-9 {
			t.Fatalf("tool share %d mismatch: before=%+v after=%+v", i, beforeToolShare[i], afterToolShare[i])
		}
	}

	afterTokenSummary, err := database.QueryTokenSourceSummaries(now.Add(-24*time.Hour), "mac")
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeTokenSummary) != len(afterTokenSummary) {
		t.Fatalf("token summary len mismatch: before=%+v after=%+v", beforeTokenSummary, afterTokenSummary)
	}
	for i := range beforeTokenSummary {
		if beforeTokenSummary[i].Source != afterTokenSummary[i].Source || beforeTokenSummary[i].Tokens24h != afterTokenSummary[i].Tokens24h || beforeTokenSummary[i].TokensTotal != afterTokenSummary[i].TokensTotal || math.Abs(beforeTokenSummary[i].CostTotal-afterTokenSummary[i].CostTotal) > 1e-9 {
			t.Fatalf("token summary %d mismatch: before=%+v after=%+v", i, beforeTokenSummary[i], afterTokenSummary[i])
		}
	}

	// Verify devices summary preserves totals AND non-zero FirstSeen/LastSeen (even for cold-only device "linux"!).
	afterDevices, err := database.QueryDeviceSummaries()
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeDevices) != len(afterDevices) {
		t.Fatalf("devices len mismatch: before=%+v after=%+v", beforeDevices, afterDevices)
	}
	for i := range beforeDevices {
		b, a := beforeDevices[i], afterDevices[i]
		if b.ID != a.ID || b.Events != a.Events || b.InputTokens != a.InputTokens || b.OutputTokens != a.OutputTokens || math.Abs(b.TotalCost-a.TotalCost) > 1e-9 {
			t.Fatalf("device %s totals mismatch: before=%+v after=%+v", b.ID, b, a)
		}
		if a.FirstSeen.IsZero() || a.LastSeen.IsZero() {
			t.Fatalf("expected non-zero first_seen/last_seen for archived device %s, got %+v", a.ID, a)
		}
	}

	// Verify QueryUsageRecords (for BuildCacheSavings) retains exact total input/cached/output/cost across cold + hot!
	afterUsageRecs, err := database.QueryUsageRecords(time.Time{}, "")
	if err != nil {
		t.Fatal(err)
	}
	sumUsage := func(recs []db.UsageRecord) (in, ca, cc, out int, cost float64) {
		for _, r := range recs {
			in += r.InputTokens
			ca += r.CachedTokens
			cc += r.CacheCreationTokens
			out += r.OutputTokens
			cost += r.CostUSD
		}
		return
	}
	bIn, bCa, bCc, bOut, bCost := sumUsage(beforeUsageRecs)
	aIn, aCa, aCc, aOut, aCost := sumUsage(afterUsageRecs)
	if bIn != aIn || bCa != aCa || bCc != aCc || bOut != aOut || math.Abs(bCost-aCost) > 1e-9 {
		t.Fatalf("QueryUsageRecords totals mismatch: before=(%d,%d,%d,%d,%f) after=(%d,%d,%d,%d,%f)",
			bIn, bCa, bCc, bOut, bCost, aIn, aCa, aCc, aOut, aCost)
	}

	// CompactAndVacuum must succeed.
	if err := database.CompactAndVacuum(); err != nil {
		t.Fatalf("CompactAndVacuum failed: %v", err)
	}
}

func TestSessionWatermarkPreventsDoubleCountingResumedCodexSessions(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "codex_wm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	day4 := day1.Add(72 * time.Hour)
	day5 := day1.Add(96 * time.Hour)
	day8 := day1.Add(168 * time.Hour)
	day9 := day1.Add(192 * time.Hour)

	// Day 1: initial cumulative snapshot (explicit old updated_at so archive picks it up).
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, duration_ms, timed_output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES (?, ?, ?, 'Codex', 'gpt-5.5', 'proj', 1000, 200, 0, 100, 5000, 80, 1.00, '/s1.jsonl', 'mac', 0)`,
		"codex-session:s1",
		day1.Format("2006-01-02T15:04:05.000000000Z"),
		day1.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}

	// Day 4: Archive >48h rows.
	res, err := database.ArchiveColdUsage(day4.Add(-48 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if res.ArchivedRows != 1 || res.WatermarksUpdated != 1 {
		t.Fatalf("expected 1 archived row and 1 watermark, got %+v", res)
	}

	// Re-emitting exact same cumulative snapshot must be a complete NOOP (zero double-counting!).
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Codex", Model: "gpt-5.5", Project: "proj",
		InputTokens: 1000, CachedTokens: 200, OutputTokens: 100,
		DurationMS: 5000, TimedOutputTokens: 80, UUID: "codex-session:s1",
	}, 1.00, day1, "/s1.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}
	cost, in, ca, _, out, err := database.QueryPeriodStatsAll("mac", "Codex")
	if err != nil {
		t.Fatal(err)
	}
	if in != 1000 || ca != 200 || out != 100 || math.Abs(cost-1.00) > 1e-9 {
		t.Fatalf("re-emitting unchanged archived session double-counted: cost=%f in=%d ca=%d out=%d", cost, in, ca, out)
	}

	// Day 5: Session resumes and grows to cumulative 1600/350/180, dur=9000, timed=140, cost=1.75.
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Codex", Model: "gpt-5.5", Project: "proj",
		InputTokens: 1600, CachedTokens: 350, OutputTokens: 180,
		DurationMS: 9000, TimedOutputTokens: 140, UUID: "codex-session:s1",
	}, 1.75, day5, "/s1.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}
	cost, in, ca, _, out, err = database.QueryPeriodStatsAll("mac", "Codex")
	if err != nil {
		t.Fatal(err)
	}
	if in != 1600 || ca != 350 || out != 180 || math.Abs(cost-1.75) > 1e-9 {
		t.Fatalf("expected exact cumulative 1600/350/180/$1.75 after resume, got cost=%f in=%d ca=%d out=%d", cost, in, ca, out)
	}

	// Day 5 + 10m: Session grows again to cumulative 2000/450/220, dur=11000, timed=180, cost=2.20.
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Codex", Model: "gpt-5.5", Project: "proj",
		InputTokens: 2000, CachedTokens: 450, OutputTokens: 220,
		DurationMS: 11000, TimedOutputTokens: 180, UUID: "codex-session:s1",
	}, 2.20, day5.Add(10*time.Minute), "/s1.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}
	cost, in, ca, _, out, err = database.QueryPeriodStatsAll("mac", "Codex")
	if err != nil {
		t.Fatal(err)
	}
	if in != 2000 || ca != 450 || out != 220 || math.Abs(cost-2.20) > 1e-9 {
		t.Fatalf("expected exact cumulative 2000/450/220/$2.20 after second update, got cost=%f in=%d ca=%d out=%d", cost, in, ca, out)
	}

	// Backdate updated_at of hot epoch row so Day 8 archive folds it cleanly.
	if err := database.RawExec("UPDATE usage_records SET updated_at = ? WHERE uuid LIKE 'codex-session:s1%'", day5.Format("2006-01-02T15:04:05.000000000Z")); err != nil {
		t.Fatal(err)
	}
	res2, err := database.ArchiveColdUsage(day8.Add(-48 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if res2.ArchivedRows != 1 || res2.WatermarksUpdated != 1 {
		t.Fatalf("expected second epoch archive to update watermark, got %+v", res2)
	}

	// Recalculate prices (double all prices!) -> watermark cost must also update from $2.20 -> $4.40!
	if _, err := database.RecalculateUsageCosts(func(_ string, in, _, _, out int) (float64, error) {
		return float64(in)*0.002 + float64(out)*0.002, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Day 9: Resume a third time with cumulative 2500/550/270 -> new total cost = 2500*0.002 + 270*0.002 = 5.54.
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Codex", Model: "gpt-5.5", Project: "proj",
		InputTokens: 2500, CachedTokens: 550, OutputTokens: 270,
		DurationMS: 14000, TimedOutputTokens: 230, UUID: "codex-session:s1",
	}, 5.54, day9, "/s1.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}
	cost, in, ca, _, out, err = database.QueryPeriodStatsAll("mac", "Codex")
	if err != nil {
		t.Fatal(err)
	}
	if in != 2500 || ca != 550 || out != 270 || math.Abs(cost-5.54) > 1e-6 {
		t.Fatalf("expected exact cumulative 2500/550/270/$5.54 after recalc+resume, got cost=%f in=%d ca=%d out=%d", cost, in, ca, out)
	}
}

func TestTieredMutationsSupersedeRecalcAndExportCSV(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "mutations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	oldTS := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	hotTS := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// Insert cold row with $0 cost and variant metadata, plus hot row.
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('agy:old:1', ?, ?, 'Antigravity', 'gemini-3.8-flash', 'gemini-3.8-flash-n', 'MODEL_PLACEHOLDER_M319', 'projA', 1000, 0, 0, 200, 0.0, 'agy-db://old', 'dev1', 0)`,
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319",
		Project: "projA", InputTokens: 500, OutputTokens: 100, UUID: "agy:hot:1",
	}, 0.50, hotTS, "agy-db://hot", "dev1"); err != nil {
		t.Fatal(err)
	}
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('dev2-old', ?, ?, 'Claude Code', 'claude-opus-4-7', 'projB', 2000, 0, 0, 400, 2.00, '/d2.jsonl', 'dev2', 0)`,
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}

	if _, err := database.ArchiveColdUsage(hotTS.Add(-48 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	// HasZeroCostUsageRecords must detect the $0 cold rollup!
	hasZero, err := database.HasZeroCostUsageRecords()
	if err != nil {
		t.Fatal(err)
	}
	if !hasZero {
		t.Fatal("expected HasZeroCostUsageRecords to detect $0 cold rollup row")
	}

	// RecalculateUsageCosts must update hot + cold rollups + variants!
	changed, err := database.RecalculateUsageCosts(func(_ string, in, _, _, out int) (float64, error) {
		return float64(in+out) * 0.001, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed < 2 {
		t.Fatalf("expected recalculated hot and cold rows, got %d", changed)
	}
	// dev1: cold (1200 * 0.001 = 1.20) + hot (600 * 0.001 = 0.60) = 1.80
	cost, _, _, _, _, err := database.QueryPeriodStatsAll("dev1", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(cost-1.80) > 1e-9 {
		t.Fatalf("expected recalculated dev1 total cost 1.80, got %f", cost)
	}
	variants, err := database.QueryModelVariantsSince(time.Time{}, "dev1", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	vList := variants[db.ModelVariantKey{Source: "Antigravity", Model: "gemini-3.8-flash"}]
	if len(vList) != 1 || math.Abs(vList[0].CostUSD-1.80) > 1e-9 {
		t.Fatalf("expected recalculated variant cost 1.80, got %+v", vList)
	}

	// ExportCSV must export BOTH cold rollups AND hot rows and round-trip cleanly!
	var buf bytes.Buffer
	exported, err := database.ExportCSV(&buf, "")
	if err != nil {
		t.Fatal(err)
	}
	if exported != 3 {
		t.Fatalf("expected 3 exported rows (2 cold rollups + 1 hot), got %d\n%s", exported, buf.String())
	}
	dstDB, err := db.New(filepath.Join(t.TempDir(), "import.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dstDB.Close()
	imported, _, err := dstDB.ImportCSV(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if imported != 3 {
		t.Fatalf("expected 3 imported rows, got %d", imported)
	}
	srcCost, srcIn, _, _, srcOut, _ := database.QueryPeriodStatsAll("", "")
	dstCost, dstIn, _, _, dstOut, _ := dstDB.QueryPeriodStatsAll("", "")
	if srcIn != dstIn || srcOut != dstOut || math.Abs(srcCost-dstCost) > 1e-4 {
		t.Fatalf("CSV roundtrip mismatch: src=(%f,%d,%d) dst=(%f,%d,%d)", srcCost, srcIn, srcOut, dstCost, dstIn, dstOut)
	}

	// SupersedeDevice must hide dev1 across hot + cold rollups + variants!
	supersededCount, err := database.SupersedeDevice("dev1")
	if err != nil {
		t.Fatal(err)
	}
	if supersededCount < 2 {
		t.Fatalf("expected superseded count >= 2 (hot+cold), got %d", supersededCount)
	}
	cost, in, _, _, _, err := database.QueryPeriodStatsAll("dev1", "")
	if err != nil {
		t.Fatal(err)
	}
	if cost != 0 || in != 0 {
		t.Fatalf("expected zeroed dev1 after supersede, got cost=%f in=%d", cost, in)
	}
	variantsAfter, err := database.QueryModelVariantsSince(time.Time{}, "dev1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(variantsAfter) != 0 {
		t.Fatalf("expected zero dev1 variants after supersede, got %+v", variantsAfter)
	}
	// dev2 must remain intact!
	dev2Cost, dev2In, _, _, _, err := database.QueryPeriodStatsAll("dev2", "")
	if err != nil {
		t.Fatal(err)
	}
	if dev2In != 2000 || math.Abs(dev2Cost-2.40) > 1e-9 {
		t.Fatalf("expected dev2 untouched after dev1 supersede, got cost=%f in=%d", dev2Cost, dev2In)
	}
}

func TestSyncRollupsPaginationAndIdempotentUpsertDeletesOverlappingHotRows(t *testing.T) {
	srcDB, err := db.New(filepath.Join(t.TempDir(), "src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()

	dstDB, err := db.New(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dstDB.Close()

	oldTS := time.Date(2026, 11, 10, 8, 15, 0, 0, time.UTC)
	cutoff := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

	// Seed identical hot rows into BOTH srcDB and dstDB (simulating peer already synced hot rows before src archived!).
	for _, d := range []*db.DB{srcDB, dstDB} {
		if err := d.RawExec(
			`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
			 VALUES
			 ('agy:c1:1', ?, ?, 'Antigravity', 'gemini-3.8-flash', 'gemini-3.8-flash-n', 'MODEL_PLACEHOLDER_M319', 'proj', 1000, 400, 0, 100, 0.50, 'agy-db://c1', 'mac', 0),
			 ('c-1', ?, ?, 'Claude Code', 'claude-opus-4-7', '', '', 'proj', 2000, 500, 100, 200, 2.00, '/a.jsonl', 'mac', 0)`,
			oldTS.Format("2006-01-02T15:04:05.000000000Z"), oldTS.Format("2006-01-02T15:04:05.000000000Z"),
			oldTS.Add(time.Hour).Format("2006-01-02T15:04:05.000000000Z"), oldTS.Add(time.Hour).Format("2006-01-02T15:04:05.000000000Z"),
		); err != nil {
			t.Fatal(err)
		}
	}

	// srcDB archives its rows into cold rollups + variants.
	if _, err := srcDB.ArchiveColdUsage(cutoff); err != nil {
		t.Fatal(err)
	}

	// Paginate rollups with limit=1!
	page1, err := srcDB.QuerySyncRollupsPage(time.Time{}, 0, time.Time{}, 0, 1, "mac", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Rollups) != 1 || !page1.HasMore || page1.NextAfterID == 0 {
		t.Fatalf("expected paginated first rollup page, got %+v", page1)
	}
	if len(page1.Variants) != 1 || page1.VariantHasMore {
		t.Fatalf("expected 1 variant on first page, got %+v", page1)
	}

	page2, err := srcDB.QuerySyncRollupsPage(page1.NextUpdatedAt, page1.NextAfterID, page1.VariantNextUpdatedAt, page1.VariantNextAfterID, 1, "mac", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Rollups) != 1 || page2.HasMore {
		t.Fatalf("expected second final rollup page, got %+v", page2)
	}

	// Apply rollups & variants TWICE onto dstDB (which still had the old hot rows!).
	allRollups := append(page1.Rollups, page2.Rollups...)
	for pass := 0; pass < 2; pass++ {
		for _, r := range allRollups {
			if err := dstDB.UpsertSyncRollup(r); err != nil {
				t.Fatal(err)
			}
		}
		for _, v := range page1.Variants {
			if err := dstDB.UpsertSyncVariantRollup(v); err != nil {
				t.Fatal(err)
			}
		}
	}

	// dstDB totals MUST equal exact single-counted totals (NOT double-counted with old hot rows!).
	cost, in, _, _, out, err := dstDB.QueryPeriodStatsAll("mac", "")
	if err != nil {
		t.Fatal(err)
	}
	if in != 3000 || out != 300 || math.Abs(cost-2.50) > 1e-9 {
		t.Fatalf("expected zero double-counting after rollup sync onto peer with hot rows, got cost=%f in=%d out=%d", cost, in, out)
	}
	variants, err := dstDB.QueryModelVariantsSince(time.Time{}, "mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	vList := variants[db.ModelVariantKey{Source: "Antigravity", Model: "gemini-3.8-flash"}]
	if len(vList) != 1 || vList[0].Events != 1 || vList[0].InputTokens != 1000 {
		t.Fatalf("expected single-counted synced variant, got %+v", vList)
	}
}

func TestSupersedeLegacyAntigravityRPCByOffsetPrefixOnlyAffectsLocalBackfilledCascades(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "agy_rpc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Now().UTC()
	// Legacy RPC rows for cascade c1 (backfilled), c2 (NOT backfilled), and remote device c1.
	for _, r := range []struct {
		uuid, path, dev string
		in              int
		cost            float64
	}{
		{"agy:c1:0", "agy://c1", "local-mac", 1000, 1.00},
		{"agy:c1:1", "agy://c1", "local-mac", 1000, 1.00},
		{"agy:c2:0", "agy://c2", "local-mac", 500, 0.50},
		{"agy:c1:0", "agy://c1", "remote-box", 700, 0.70},
	} {
		if err := database.InsertUsageWithTime(model.TokenUsage{
			Source: "Antigravity", Model: "gemini-3.8-flash", InputTokens: r.in, OutputTokens: 50, UUID: r.uuid,
		}, r.cost, now.Add(-time.Hour), r.path, r.dev); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate convdb backfill of c1 (writes agy:c1:2 + agy:c1:5 with new file_path and sets offset agy:convdb:c1).
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319",
		InputTokens: 2000, OutputTokens: 100, UUID: "agy:c1:2",
	}, 2.00, now.Add(-time.Hour), "agy-db://c1", "local-mac"); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOffset("agy:convdb:c1", 2); err != nil {
		t.Fatal(err)
	}

	superseded, err := database.SupersedeLegacyAntigravityRPCByOffsetPrefix("local-mac", "agy:convdb:")
	if err != nil {
		t.Fatal(err)
	}
	if superseded != 2 {
		t.Fatalf("expected 2 legacy local c1 RPC rows superseded, got %d", superseded)
	}

	// Local total = c1 convdb (2000) + c2 untouched legacy (500) = 2500.
	cost, in, _, _, _, err := database.QueryPeriodStatsAll("local-mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if in != 2500 || math.Abs(cost-2.50) > 1e-9 {
		t.Fatalf("expected local Antigravity in=2500 cost=2.50, got in=%d cost=%f", in, cost)
	}
	// Remote device must be completely untouched (700, $0.70).
	rcost, rin, _, _, _, err := database.QueryPeriodStatsAll("remote-box", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if rin != 700 || math.Abs(rcost-0.70) > 1e-9 {
		t.Fatalf("expected remote Antigravity untouched (700, 0.70), got in=%d cost=%f", rin, rcost)
	}
}

func TestRunHotColdMigrationIfNeededRunsOnceAndReclaimsSpace(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "migrate_once.db")
	database, err := db.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	oldTS := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	if err := database.RunInTx(func(tx *db.Tx) error {
		for i := 0; i < 500; i++ {
			if err := tx.InsertUsageWithTime(model.TokenUsage{
				Source: "Claude Code", Model: "claude-opus-4-7", Project: "p1",
				InputTokens: 100, OutputTokens: 20, UUID: "bulk-" + string(rune('0'+i/100)) + "-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String(),
			}, 0.10, oldTS.Add(time.Duration(i)*time.Second), "/long/path/to/session/file.jsonl", "mac"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.RawExec("UPDATE usage_records SET updated_at = ?", oldTS.Format("2006-01-02T15:04:05.000000000Z")); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	res, ran, err := database.RunHotColdMigrationIfNeeded(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if !ran || res.ArchivedRows != 500 {
		t.Fatalf("expected migration to run and archive 500 rows, got ran=%v res=%+v", ran, res)
	}

	// Second call must skip (gated by migration:hot-cold-tier-v1).
	res2, ran2, err := database.RunHotColdMigrationIfNeeded(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if ran2 || res2.ArchivedRows != 0 {
		t.Fatalf("expected second migration call to skip, got ran=%v res=%+v", ran2, res2)
	}

	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
}

func TestRunHotColdMigrationArchivesFreshlyBackfilledOldRowsWhileKeepingFreshTombstones(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fresh_backfill_migrate.db")
	database, err := db.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Now().UTC()
	oldTS := now.Add(-15 * 24 * time.Hour)
	cutoff := now.Add(-48 * time.Hour)

	// Freshly backfilled historical Antigravity row: old log_timestamp, brand-new updated_at (NOW).
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", RawModel: "gemini-3.8-flash-n", ModelEnum: "MODEL_PLACEHOLDER_M319",
		Project: "token", InputTokens: 2000, CachedTokens: 1000, OutputTokens: 300,
		DurationMS: 1200, TimedOutputTokens: 300, UUID: "agy:backfill:2",
	}, 0.50, oldTS, "agy-db://backfill", "mac"); err != nil {
		t.Fatal(err)
	}
	// Freshly superseded legacy RPC row: old log_timestamp, brand-new updated_at (NOW), superseded = 1.
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", Project: "token",
		InputTokens: 2000, OutputTokens: 300, UUID: "agy:backfill:0",
	}, 0.50, oldTS, "agy://backfill", "mac"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.SupersedeUsageBySourceFilePathDeviceUUIDPrefix("Antigravity", "agy://backfill", "mac", "agy:backfill:"); err != nil {
		t.Fatal(err)
	}

	// Regular periodic ArchiveColdUsage(cutoff) MUST still keep the freshly updated active row in hot table.
	periodicRes, err := database.ArchiveColdUsage(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if periodicRes.ArchivedRows != 0 || periodicRes.PurgedSuperseded != 0 {
		t.Fatalf("expected periodic ArchiveColdUsage to preserve recently-updated rows, got %+v", periodicRes)
	}

	// Initial RunHotColdMigrationIfNeeded(cutoff) MUST archive the freshly backfilled active row
	// (updatedCutoff=zero) while preserving the fresh superseded tombstone for LAN propagation!
	migRes, ran, err := database.RunHotColdMigrationIfNeeded(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if !ran || migRes.ArchivedRows != 1 || migRes.VariantBuckets != 1 || migRes.PurgedSuperseded != 0 {
		t.Fatalf("expected migration to archive 1 freshly backfilled row (1 variant) and keep fresh tombstone, got ran=%v res=%+v", ran, migRes)
	}

	// Verify only the fresh tombstone remains in usage_records.
	syncRecs, err := database.QuerySyncRecordsSince(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(syncRecs) != 1 || !syncRecs[0].Superseded || syncRecs[0].UUID != "agy:backfill:0" {
		t.Fatalf("expected only fresh superseded tombstone to remain in hot table, got %+v", syncRecs)
	}
	// Verify archived totals & variants are intact.
	cost, in, _, _, out, err := database.QueryPeriodStatsAll("mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if in != 2000 || out != 300 || math.Abs(cost-0.50) > 1e-9 {
		t.Fatalf("expected archived totals preserved (2000/300/$0.50), got in=%d out=%d cost=%f", in, out, cost)
	}
	variants, err := database.QueryModelVariantsSince(time.Time{}, "mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if len(variants[db.ModelVariantKey{Source: "Antigravity", Model: "gemini-3.8-flash"}]) != 1 {
		t.Fatalf("expected archived variant preserved, got %+v", variants)
	}
}

func TestUpsertSyncRecordPreventsHotAfterColdResurrectionAndLegacyCodexDoubleCount(t *testing.T) {
	t.Run("hot_after_cold_resurrection_blocked", func(t *testing.T) {
		database, err := db.New(filepath.Join(t.TempDir(), "resurrect.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()

		t1 := time.Date(2026, 11, 10, 10, 15, 0, 0, time.UTC)
		t2 := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

		// Peer B already has Peer A's cold rollup with updated_at = T2.
		if err := database.UpsertSyncRollup(model.SyncRollupRecord{
			HourBucket: "2026-11-10 10", DeviceID: "peer-a", Source: "Claude Code", Model: "claude-opus-4-7", Project: "proj",
			Events: 1, InputTokens: 1000, CachedTokens: 200, OutputTokens: 100, CostUSD: 1.50, UpdatedAt: t2,
		}); err != nil {
			t.Fatal(err)
		}

		// Legacy Peer C relays Peer A's older raw hot row (updated_at = T1 <= T2) via /api/sync/pull.
		if err := database.UpsertSyncRecord(model.SyncRecord{
			TokenUsage: model.TokenUsage{
				Source: "Claude Code", Model: "claude-opus-4-7", Project: "proj",
				InputTokens: 1000, CachedTokens: 200, OutputTokens: 100, Timestamp: t1, UUID: "peer-a-old-1",
			},
			CostUSD:   1.50,
			FilePath:  "/a.jsonl",
			DeviceID:  "peer-a",
			UpdatedAt: t1,
		}); err != nil {
			t.Fatal(err)
		}

		// Total MUST remain single-counted (1000/100/$1.50, NOT 2000/200/$3.00!).
		cost, in, _, _, out, err := database.QueryPeriodStatsAll("peer-a", "Claude Code")
		if err != nil {
			t.Fatal(err)
		}
		if in != 1000 || out != 100 || math.Abs(cost-1.50) > 1e-9 {
			t.Fatalf("hot-after-cold sync resurrected duplicate row: in=%d out=%d cost=%f", in, out, cost)
		}
	})

	t.Run("legacy_v114_codex_resume_subtracts_watermark_while_v115_epoch_does_not", func(t *testing.T) {
		database, err := db.New(filepath.Join(t.TempDir(), "codex_sync_wm.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()

		day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		day5 := day1.Add(96 * time.Hour)

		// Peer B previously synced & archived peer-legacy's codex-session:s1 (1000/100/$1.00)
		// AND peer-v115's codex-session:s2 (1000/100/$1.00).
		for _, r := range []struct{ dev, uuid string }{
			{"peer-legacy", "codex-session:s1"},
			{"peer-v115", "codex-session:s2"},
		} {
			if err := database.RawExec(
				`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
				 VALUES (?, ?, ?, 'Codex', 'gpt-5.5', 'proj', 1000, 200, 0, 100, 1.00, '/s.jsonl', ?, 0)`,
				r.uuid, day1.Format("2006-01-02T15:04:05.000000000Z"), day1.Format("2006-01-02T15:04:05.000000000Z"), r.dev,
			); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := database.ArchiveColdUsage(day1.Add(48 * time.Hour)); err != nil {
			t.Fatal(err)
		}

		// 1. Legacy v1.14 peer resumes codex-session:s1 and sends bare cumulative 1600/350/180/$1.75.
		if err := database.UpsertSyncRecord(model.SyncRecord{
			TokenUsage: model.TokenUsage{
				Source: "Codex", Model: "gpt-5.5", Project: "proj",
				InputTokens: 1600, CachedTokens: 350, OutputTokens: 180,
				Timestamp: day5, UUID: "codex-session:s1",
			},
			CostUSD:   1.75,
			FilePath:  "/s.jsonl",
			DeviceID:  "peer-legacy",
			UpdatedAt: day5,
		}); err != nil {
			t.Fatal(err)
		}
		cost, in, _, _, out, err := database.QueryPeriodStatsAll("peer-legacy", "Codex")
		if err != nil {
			t.Fatal(err)
		}
		if in != 1600 || out != 180 || math.Abs(cost-1.75) > 1e-9 {
			t.Fatalf("legacy codex sync resume double-counted: got in=%d out=%d cost=%f, want 1600/180/$1.75", in, out, cost)
		}

		// 2. Modern v1.15 peer already subtracted watermark and sends #epoch:1 delta 600/150/80/$0.75.
		if err := database.UpsertSyncRecord(model.SyncRecord{
			TokenUsage: model.TokenUsage{
				Source: "Codex", Model: "gpt-5.5", Project: "proj",
				InputTokens: 600, CachedTokens: 150, OutputTokens: 80,
				Timestamp: day5, UUID: "codex-session:s2#epoch:1",
			},
			CostUSD:   0.75,
			FilePath:  "/s.jsonl",
			DeviceID:  "peer-v115",
			UpdatedAt: day5,
		}); err != nil {
			t.Fatal(err)
		}
		cost2, in2, _, _, out2, err := database.QueryPeriodStatsAll("peer-v115", "Codex")
		if err != nil {
			t.Fatal(err)
		}
		if in2 != 1600 || out2 != 180 || math.Abs(cost2-1.75) > 1e-9 {
			t.Fatalf("v1.15 #epoch:1 codex sync delta under-counted: got in=%d out=%d cost=%f, want 1600/180/$1.75", in2, out2, cost2)
		}
	})
}

func TestQueryModelVariantsGroupingAndEmptyRawExclusion(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "variants_group.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC)
	old1 := now.Add(-72 * time.Hour)
	old2 := now.Add(-60 * time.Hour)
	hot1 := now.Add(-30 * time.Minute)
	hot2 := now.Add(-10 * time.Minute)

	insertAt := func(uuid, modelName, rawModel, modelEnum string, in, cached, cc, out int, cost float64, ts time.Time) {
		t.Helper()
		if err := database.RawExec(
			`INSERT INTO usage_records (
				uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project,
				input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
				cost_usd, file_path, device_id, superseded
			) VALUES (?, ?, ?, 'Antigravity', ?, ?, ?, 'proj', ?, ?, ?, ?, ?, 'agy-db://c', 'local', 0)`,
			uuid,
			ts.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			ts.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			modelName, rawModel, modelEnum, in, cached, cc, out, cost,
		); err != nil {
			t.Fatal(err)
		}
	}

	// gemini-4-neon split across 3 effort enums (cold + hot) -> must collapse to 1 row with empty ModelEnum.
	insertAt("agy:n1", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M535", 1000, 400, 10, 100, 0.30, old1)
	insertAt("agy:n2", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M532", 2000, 800, 20, 200, 0.60, old2)
	insertAt("agy:n3", "gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M533", 500, 200, 5, 50, 0.15, hot1)

	// gemini-3.8-flash:
	// - empty & whitespace raw_model with enum M318 (cold + hot) -> must be EXCLUDED.
	insertAt("agy:f0-cold", "gemini-3.8-flash", "", "MODEL_PLACEHOLDER_M318", 9999, 0, 0, 999, 9.99, old1)
	insertAt("agy:f0-hot", "gemini-3.8-flash", "   ", "MODEL_PLACEHOLDER_M318", 8888, 0, 0, 888, 8.88, hot1)
	// - gemini-3.8-flash-n across M319 (cold) + M318 (hot) -> collapse to 1 row, ModelEnum == "".
	insertAt("agy:fn1", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M319", 1200, 300, 0, 120, 0.25, old1)
	insertAt("agy:fn2", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M318", 800, 200, 0, 80, 0.15, hot2)
	insertAt("agy:fn3", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M319", 500, 100, 0, 50, 0.10, hot1)
	// - gemini-3.8-flash sharing single non-empty enum M300 (cold + hot) -> keep ModelEnum == "MODEL_PLACEHOLDER_M300".
	insertAt("agy:fb1", "gemini-3.8-flash", "gemini-3.8-flash", "MODEL_PLACEHOLDER_M300", 600, 100, 0, 60, 0.50, old2)
	insertAt("agy:fb2", "gemini-3.8-flash", "gemini-3.8-flash", "MODEL_PLACEHOLDER_M300", 400, 50, 0, 40, 0.40, hot1)

	// Single non-empty enum combined with empty enum -> keep the single distinct non-empty enum.
	insertAt("agy:o1", "orchestrator", "gemini-pro-orchestrator-neon", "MODEL_PLACEHOLDER_M537", 300, 0, 0, 30, 0.05, old1)
	insertAt("agy:o2", "orchestrator", "gemini-pro-orchestrator-neon", "", 200, 0, 0, 20, 0.03, hot1)

	// Archive >48h rows to verify hot+cold UNION ALL grouping parity.
	if _, err := database.ArchiveColdUsage(now.Add(-48 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	variants, err := database.QueryModelVariantsSince(time.Time{}, "local", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}

	// 1. gemini-4-neon: 1 merged row, empty ModelEnum, summed counters, max last_seen.
	neon := variants[db.ModelVariantKey{Source: "Antigravity", Model: "gemini-4-neon"}]
	if len(neon) != 1 {
		t.Fatalf("expected 1 collapsed gemini-4-neon variant, got %+v", neon)
	}
	if neon[0].RawModel != "gemini-4-neon" || neon[0].ModelEnum != "" ||
		neon[0].Events != 3 || neon[0].InputTokens != 3500 || neon[0].CachedTokens != 1400 ||
		neon[0].CacheCreationTokens != 35 || neon[0].OutputTokens != 350 ||
		math.Abs(neon[0].CostUSD-1.05) > 1e-9 || neon[0].LastSeen != hot1.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected collapsed gemini-4-neon variant: %+v", neon[0])
	}

	// 2. gemini-3.8-flash: 2 rows (no empty raw_model!), sorted by events DESC (3 then 2).
	flash := variants[db.ModelVariantKey{Source: "Antigravity", Model: "gemini-3.8-flash"}]
	if len(flash) != 2 {
		t.Fatalf("expected 2 merged gemini-3.8-flash variants without empty raw_model, got %+v", flash)
	}
	if flash[0].RawModel != "gemini-3.8-flash-n" || flash[0].ModelEnum != "" ||
		flash[0].Events != 3 || flash[0].InputTokens != 2500 || flash[0].CachedTokens != 600 ||
		flash[0].OutputTokens != 250 || math.Abs(flash[0].CostUSD-0.50) > 1e-9 ||
		flash[0].LastSeen != hot2.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected first gemini-3.8-flash variant: %+v", flash[0])
	}
	if flash[1].RawModel != "gemini-3.8-flash" || flash[1].ModelEnum != "MODEL_PLACEHOLDER_M300" ||
		flash[1].Events != 2 || flash[1].InputTokens != 1000 || flash[1].CachedTokens != 150 ||
		flash[1].OutputTokens != 100 || math.Abs(flash[1].CostUSD-0.90) > 1e-9 ||
		flash[1].LastSeen != hot1.UTC().Format(time.RFC3339) {
		t.Fatalf("unexpected second gemini-3.8-flash variant: %+v", flash[1])
	}

	// 3. orchestrator: single distinct non-empty enum preserved when merged with empty enum.
	orch := variants[db.ModelVariantKey{Source: "Antigravity", Model: "orchestrator"}]
	if len(orch) != 1 || orch[0].RawModel != "gemini-pro-orchestrator-neon" ||
		orch[0].ModelEnum != "MODEL_PLACEHOLDER_M537" || orch[0].Events != 2 {
		t.Fatalf("unexpected orchestrator variant: %+v", orch)
	}
}

func assertModelStatsEqual(t *testing.T, label string, before, after []db.ModelStat) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s model stats len mismatch:\nbefore=%+v\nafter =%+v", label, before, after)
	}
	for i := range before {
		b, a := before[i], after[i]
		if b.Source != a.Source || b.Model != a.Model || b.Events != a.Events ||
			b.InputTokens != a.InputTokens || b.CachedTokens != a.CachedTokens ||
			b.CacheCreationTokens != a.CacheCreationTokens || b.OutputTokens != a.OutputTokens ||
			b.TimedOutputTokens != a.TimedOutputTokens || b.DurationMS != a.DurationMS ||
			b.TimedEvents != a.TimedEvents || math.Abs(b.TotalCost-a.TotalCost) > 1e-9 {
			t.Fatalf("%s model stat %d mismatch:\nbefore=%+v\nafter =%+v", label, i, b, a)
		}
	}
}

func assertVariantsMapEqual(t *testing.T, label string, before, after map[db.ModelVariantKey][]model.ModelVariant) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%s variants map len mismatch:\nbefore=%+v\nafter =%+v", label, before, after)
	}
	for k, bv := range before {
		av := after[k]
		if len(bv) != len(av) {
			t.Fatalf("%s variants len mismatch for %+v:\nbefore=%+v\nafter =%+v", label, k, bv, av)
		}
		for i := range bv {
			if bv[i].RawModel != av[i].RawModel || bv[i].ModelEnum != av[i].ModelEnum ||
				bv[i].Events != av[i].Events || bv[i].InputTokens != av[i].InputTokens ||
				bv[i].CachedTokens != av[i].CachedTokens || bv[i].CacheCreationTokens != av[i].CacheCreationTokens ||
				bv[i].OutputTokens != av[i].OutputTokens || bv[i].LastSeen != av[i].LastSeen ||
				math.Abs(bv[i].CostUSD-av[i].CostUSD) > 1e-9 {
				t.Fatalf("%s variant %d mismatch for %+v:\nbefore=%+v\nafter =%+v", label, i, k, bv[i], av[i])
			}
		}
	}
}
