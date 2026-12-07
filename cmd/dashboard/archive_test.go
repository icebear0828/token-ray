package main

import (
	"context"
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"ai-flight-dashboard/internal/dashboard"
	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
)

func TestRunStartupHotColdMigrationSupersedesLocalAgyRPCAndMigratesOnce(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "startup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	oldTS := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// Seed legacy local RPC row + convdb replacement row + remote RPC row + Claude cold row.
	for _, r := range []struct {
		uuid, src, mdl, rawMdl, enum, path, dev string
		in                                      int
		cost                                    float64
	}{
		{"agy:c1:0", "Antigravity", "gemini-3.8-flash", "", "", "agy://c1", "my-mac", 1000, 1.00},
		{"agy:c1:2", "Antigravity", "gemini-3.8-flash", "gemini-3.8-flash-n", "MODEL_PLACEHOLDER_M319", "agy-db://c1", "my-mac", 1000, 1.00},
		{"agy:c1:0", "Antigravity", "gemini-3.8-flash", "", "", "agy://c1", "remote-peer", 500, 0.50},
		{"claude:old", "Claude Code", "claude-opus-4-7", "", "", "/c.jsonl", "my-mac", 2000, 2.00},
	} {
		if err := database.RawExec(
			`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'proj', ?, 0, 0, 50, ?, ?, ?, 0)`,
			r.uuid, oldTS.Format("2006-01-02T15:04:05.000000000Z"), oldTS.Format("2006-01-02T15:04:05.000000000Z"),
			r.src, r.mdl, r.rawMdl, r.enum, r.in, r.cost, r.path, r.dev,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SetOffset("agy:convdb:c1", 1); err != nil {
		t.Fatal(err)
	}

	cache := dashboard.NewStatsCache(time.Minute)
	builds := 0
	key := dashboard.StatsCacheKey{DeviceID: "all", Period: "ALL"}
	_, _, _ = cache.GetJSON(key, func() (*model.StatsResponse, error) {
		builds++
		return &model.StatsResponse{}, nil
	})

	res, ran, err := runStartupHotColdMigration(database, "my-mac", cache, now.Add(-db.DefaultHotRetention))
	if err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("expected startup hot-cold migration to run")
	}
	// Archived rows: agy:c1:2 (local), agy:c1:0 (remote), claude:old (local) = 3 active rows.
	// Legacy agy://c1 local row was superseded right before archive (its updated_at is recent, so it stays as tombstone for LAN sync).
	if res.ArchivedRows != 3 {
		t.Fatalf("expected 3 archived active rows, got %+v", res)
	}

	// Verify local Antigravity did NOT double-count legacy RPC row (1000 in, $1.00, NOT 2000/$2.00).
	cost, in, _, _, _, err := database.QueryPeriodStatsAll("my-mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if in != 1000 || math.Abs(cost-1.00) > 1e-9 {
		t.Fatalf("expected single-counted local Antigravity (1000, $1.00), got in=%d cost=%f", in, cost)
	}
	// Verify remote peer untouched (500, $0.50).
	rcost, rin, _, _, _, err := database.QueryPeriodStatsAll("remote-peer", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if rin != 500 || math.Abs(rcost-0.50) > 1e-9 {
		t.Fatalf("expected remote peer untouched (500, $0.50), got in=%d cost=%f", rin, rcost)
	}
	// Verify statsCache was cleared.
	_, _, _ = cache.GetJSON(key, func() (*model.StatsResponse, error) {
		builds++
		return &model.StatsResponse{}, nil
	})
	if builds != 2 {
		t.Fatalf("expected statsCache to be cleared after migration, builds=%d", builds)
	}

	// Second call must be a gated no-op.
	_, ranAgain, err := runStartupHotColdMigration(database, "my-mac", cache, now.Add(-db.DefaultHotRetention))
	if err != nil {
		t.Fatal(err)
	}
	if ranAgain {
		t.Fatal("expected second startup migration call to skip")
	}
}

func TestPeriodicArchiverArchivesColdRowsAndClearsCache(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "periodic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	oldTS := time.Now().UTC().Add(-72 * time.Hour)
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('old-periodic', ?, ?, 'Claude Code', 'claude-opus-4-7', 'proj', 1000, 0, 0, 100, 1.00, '/p.jsonl', 'local', 0)`,
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}

	cache := dashboard.NewStatsCache(time.Minute)
	var builds atomic.Int32
	key := dashboard.StatsCacheKey{DeviceID: "all", Period: "ALL"}
	_, _, _ = cache.GetJSON(key, func() (*model.StatsResponse, error) {
		builds.Add(1)
		return &model.StatsResponse{}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runPeriodicArchiver(ctx, database, cache, db.DefaultHotRetention, 25*time.Millisecond)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		recs, err := database.QuerySyncRecordsSince(time.Time{})
		if err == nil && len(recs) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-done

	recs, err := database.QuerySyncRecordsSince(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("expected periodic archiver to move old row out of hot table, still have %d rows", len(recs))
	}
	cost, in, _, _, _, err := database.QueryPeriodStatsAll("local", "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	if in != 1000 || math.Abs(cost-1.00) > 1e-9 {
		t.Fatalf("expected archived totals preserved (1000, $1.00), got in=%d cost=%f", in, cost)
	}
	_, _, _ = cache.GetJSON(key, func() (*model.StatsResponse, error) {
		builds.Add(1)
		return &model.StatsResponse{}, nil
	})
	if builds.Load() < 2 {
		t.Fatalf("expected periodic archiver to clear statsCache, builds=%d", builds.Load())
	}
}

func TestRunCompactDBArchivesVacuumsAndSetsMigrationKey(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "compact.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	oldTS := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	if err := database.RawExec(
		`INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('old-1', ?, ?, 'Claude Code', 'claude-opus-4-7', 'proj', 1500, 0, 0, 150, 1.50, '/c.jsonl', 'local', 0)`,
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
		oldTS.Format("2006-01-02T15:04:05.000000000Z"),
	); err != nil {
		t.Fatal(err)
	}

	res, _, err := runCompactDB(database, "local", time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.ArchivedRows != 1 {
		t.Fatalf("expected 1 archived row, got %+v", res)
	}
	done, err := database.GetOffset(db.HotColdTierMigrationKey)
	if err != nil || done != 1 {
		t.Fatalf("expected HotColdTierMigrationKey=1, got %d (err=%v)", done, err)
	}
}
