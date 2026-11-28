package db_test

import (
	"database/sql"
	"math"
	"path/filepath"
	"testing"
	"time"

	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
)

func TestReadPoolDoesNotBlockOnActiveWriteTransaction(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "concurrent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", InputTokens: 500, OutputTokens: 100, DurationMS: 1000, TimedOutputTokens: 100, UUID: "seed-1"},
		1.50, now.Add(-10*time.Minute), "/seed.jsonl", "local",
	); err != nil {
		t.Fatal(err)
	}

	txStarted := make(chan struct{})
	releaseTx := make(chan struct{})
	txDone := make(chan error, 1)

	go func() {
		txDone <- database.RunInTx(func(tx *db.Tx) error {
			if err := tx.InsertUsageWithTime(
				model.TokenUsage{Source: "Codex", Model: "gpt-5.5", InputTokens: 200, OutputTokens: 50, UUID: "in-flight-1"},
				0.50, now, "/tx.jsonl", "local",
			); err != nil {
				return err
			}
			close(txStarted)
			<-releaseTx
			return nil
		})
	}()

	<-txStarted

	readDone := make(chan error, 1)
	go func() {
		if _, err := database.QueryDevices(); err != nil {
			readDone <- err
			return
		}
		if _, err := database.QueryPeriodStatsBuckets([]db.PeriodStatsWindow{
			{Label: "1h", Since: now.Add(-1 * time.Hour)},
			{Label: "ALL"},
		}, "", ""); err != nil {
			readDone <- err
			return
		}
		if _, err := database.QueryStatsSince(now.Add(-1*time.Hour), "", ""); err != nil {
			readDone <- err
			return
		}
		if _, err := database.QueryDeviceSummaries(); err != nil {
			readDone <- err
			return
		}
		if _, err := database.QueryTokenSourceSummaries(now.Add(-24*time.Hour), ""); err != nil {
			readDone <- err
			return
		}
		readDone <- nil
	}()

	select {
	case err := <-readDone:
		if err != nil {
			close(releaseTx)
			t.Fatalf("concurrent read failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(releaseTx)
		t.Fatal("read queries blocked behind active write transaction")
	}

	close(releaseTx)
	if err := <-txDone; err != nil {
		t.Fatalf("write tx failed: %v", err)
	}
}

func TestSourceTotalsV2MigrationBackfillsTimingColumnsAndHourlyRollup(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v2_legacy.db")
	raw, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an existing v1.14.2 database with v2 source totals (missing timing columns).
	_, err = raw.Exec(`
		CREATE TABLE usage_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			log_timestamp DATETIME,
			source TEXT NOT NULL,
			model TEXT NOT NULL,
			project TEXT DEFAULT 'Default',
			input_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			cache_creation_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			timed_output_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL,
			file_path TEXT DEFAULT '',
			device_id TEXT DEFAULT 'local',
			uuid TEXT,
			superseded INTEGER DEFAULT 0
		);
		CREATE TABLE scan_offsets (file_path TEXT PRIMARY KEY, byte_offset INTEGER NOT NULL);
		CREATE TABLE known_dirs (dir_path TEXT PRIMARY KEY, last_seen DATETIME DEFAULT CURRENT_TIMESTAMP);
		CREATE TABLE device_aliases (device_id TEXT PRIMARY KEY, display_name TEXT NOT NULL);
		CREATE TABLE usage_source_totals (
			device_id TEXT NOT NULL,
			source TEXT NOT NULL,
			events INTEGER NOT NULL,
			input_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			cache_creation_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			cost_usd REAL NOT NULL,
			PRIMARY KEY (device_id, source)
		);
		INSERT INTO scan_offsets (file_path, byte_offset) VALUES ('migration:source-totals-summary-v2', 1);
		INSERT INTO usage_records (log_timestamp, source, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, duration_ms, timed_output_tokens, cost_usd, file_path, device_id, superseded)
		VALUES
			('2026-05-07T10:15:00Z', 'Claude Code', 'claude-opus-4-7', 1000, 200, 50, 100, 2500, 90, 1.50, '/a.jsonl', 'mac', 0),
			('2026-05-07T11:45:00Z', 'Claude Code', 'claude-opus-4-7', 500, 100, 25, 60, 0, 0, 0.75, '/b.jsonl', 'mac', 0),
			('2026-05-07T11:50:00Z', 'Claude Code', 'claude-opus-4-7', 999, 999, 999, 999, 9999, 999, 99.0, '/sup.jsonl', 'mac', 1);
	`)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	database, err := db.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	refNow := time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)
	buckets, err := database.QueryPeriodStatsBuckets([]db.PeriodStatsWindow{
		{Label: "1h", Since: refNow.Add(-1 * time.Hour)},
		{Label: "ALL"},
	}, "mac", "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 2 {
		t.Fatalf("expected 2 buckets, got %+v", buckets)
	}
	if buckets[0].InputTokens != 500 || buckets[0].TimedEvents != 0 || math.Abs(buckets[0].Cost-0.75) > 1e-9 {
		t.Fatalf("unexpected 1h bucket after migration: %+v", buckets[0])
	}
	if buckets[1].InputTokens != 1500 || buckets[1].TimedOutputTokens != 90 || buckets[1].DurationMS != 2500 || buckets[1].TimedEvents != 1 || math.Abs(buckets[1].Cost-2.25) > 1e-9 {
		t.Fatalf("unexpected ALL bucket after v2->v3 migration: %+v", buckets[1])
	}
}

func TestSourceTotalsAndHourlyTriggersTrackAllMutations(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "triggers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	base := time.Date(2026, 5, 7, 10, 30, 0, 0, time.UTC)
	u := model.TokenUsage{
		Source:              "Claude Code",
		Model:               "claude-opus-4-7",
		Project:             "alpha",
		InputTokens:         1000,
		CachedTokens:        200,
		CacheCreationTokens: 50,
		OutputTokens:        100,
		DurationMS:          2000,
		TimedOutputTokens:   80,
		UUID:                "u-1",
	}
	if err := database.InsertUsageWithTime(u, 1.00, base, "/a.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}

	// 1. UUID upsert moving across hour boundary & updating timing + tokens.
	u2 := u
	u2.InputTokens = 1500
	u2.OutputTokens = 120
	u2.DurationMS = 3000
	u2.TimedOutputTokens = 110
	later := base.Add(2 * time.Hour) // 12:30Z
	if err := database.InsertUsageWithTime(u2, 2.00, later, "/a.jsonl", "mac"); err != nil {
		t.Fatal(err)
	}

	// Verify old hour 10:00Z is empty and new hour 12:00Z has updated values.
	daily, err := database.QueryDailyCostBuckets(base.Truncate(time.Hour), later.Truncate(time.Hour).Add(time.Hour), db.BucketHourly, "mac", "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 || daily[0].Date != "2026-05-07 12:00" || math.Abs(daily[0].Cost-2.00) > 1e-9 || daily[0].Tokens != 1620 {
		t.Fatalf("expected moved hourly bucket at 12:00 only, got %+v", daily)
	}

	// 2. RecalculateUsageCosts updates both usage_source_totals and usage_hourly_totals.
	changed, err := database.RecalculateUsageCosts(func(_ string, _, _, _, _ int) (float64, error) {
		return 5.50, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("expected 1 recalculated row, got %d", changed)
	}

	buckets, err := database.QueryPeriodStatsBuckets([]db.PeriodStatsWindow{
		{Label: "1h", Since: later.Add(-30 * time.Minute)},
		{Label: "ALL"},
	}, "mac", "Claude Code")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range buckets {
		if math.Abs(b.Cost-5.50) > 1e-9 || b.TimedOutputTokens != 110 || b.DurationMS != 3000 || b.TimedEvents != 1 {
			t.Fatalf("expected recalculated cost & timing in bucket %s, got %+v", b.Label, b)
		}
	}

	// 3. Supersede removes from both summary tables.
	if _, err := database.SupersedeDevice("mac"); err != nil {
		t.Fatal(err)
	}
	buckets, err = database.QueryPeriodStatsBuckets([]db.PeriodStatsWindow{
		{Label: "1h", Since: later.Add(-30 * time.Minute)},
		{Label: "ALL"},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range buckets {
		if b.Cost != 0 || b.InputTokens != 0 || b.TimedOutputTokens != 0 || b.DurationMS != 0 || b.TimedEvents != 0 {
			t.Fatalf("expected zeroed bucket %s after supersede, got %+v", b.Label, b)
		}
	}
}

func TestQueryDeviceSummariesHandlesNullTimestampsAndMultipleDevices(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	t1 := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 5, 1, 16, 30, 0, 0, time.UTC)

	// Insert a NULL log_timestamp row for dev1 alongside valid rows.
	if err := database.RawExec(
		`INSERT INTO usage_records (log_timestamp, source, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES (NULL, 'Claude Code', 'm1', 50, 0, 0, 10, 0.50, '/null.jsonl', 'dev1', 0)`,
	); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "m1", InputTokens: 100, OutputTokens: 20, UUID: "d1-1"},
		1.00, t1, "/a.jsonl", "dev1",
	); err != nil {
		t.Fatal(err)
	}
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Codex", Model: "m2", InputTokens: 200, OutputTokens: 40, UUID: "d1-2"},
		2.00, t2, "/b.jsonl", "dev1",
	); err != nil {
		t.Fatal(err)
	}
	// Superseded earlier/later rows must not affect first_seen/last_seen.
	if err := database.RawExec(
		`INSERT INTO usage_records (log_timestamp, source, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id, superseded)
		 VALUES ('2020-01-01T00:00:00Z', 'Claude Code', 'm1', 999, 0, 0, 999, 99.0, '/sup.jsonl', 'dev1', 1)`,
	); err != nil {
		t.Fatal(err)
	}

	summaries, err := database.QueryDeviceSummaries()
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 device summary, got %+v", summaries)
	}
	s := summaries[0]
	if s.ID != "dev1" || s.Events != 3 || s.InputTokens != 350 || s.OutputTokens != 70 || math.Abs(s.TotalCost-3.50) > 1e-9 {
		t.Fatalf("unexpected device summary: %+v", s)
	}
	if !s.FirstSeen.Equal(t1) || !s.LastSeen.Equal(t2) {
		t.Fatalf("expected first_seen=%s last_seen=%s (ignoring NULL and superseded), got first=%s last=%s", t1, t2, s.FirstSeen, s.LastSeen)
	}
}

func TestQueryTokenSourceSummariesExactBoundaryHour(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "token_summary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// since = 2026-05-07 10:30:00Z (non-hour-aligned!)
	since := time.Date(2026, 5, 7, 10, 30, 0, 0, time.UTC)

	rows := []struct {
		src    string
		in     int
		out    int
		cost   float64
		at     time.Time
		dev    string
		isNull bool
	}{
		// Older than 24h (only in total)
		{"Claude Code", 100, 10, 1.0, since.Add(-48 * time.Hour), "dev1", false},
		// Inside same hour as since, 1 minute BEFORE since -> excluded from 24h!
		{"Claude Code", 200, 20, 2.0, since.Add(-1 * time.Minute), "dev1", false},
		// Inside same hour as since, exact at since -> included in 24h!
		{"Claude Code", 300, 30, 3.0, since, "dev1", false},
		// Full hour after since -> included in 24h!
		{"Claude Code", 400, 40, 4.0, since.Add(2 * time.Hour), "dev1", false},
		// NULL timestamp -> only in total, excluded from 24h
		{"Claude Code", 50, 5, 0.5, time.Time{}, "dev1", true},
		// Source with ONLY old rows -> Tokens24h=0, still present in result
		{"Codex", 500, 50, 5.0, since.Add(-72 * time.Hour), "dev1", false},
		// Other device -> excluded when filtering by dev1
		{"Gemini CLI", 900, 90, 9.0, since.Add(1 * time.Hour), "dev2", false},
	}
	for i, r := range rows {
		if r.isNull {
			if err := database.RawExec(
				`INSERT INTO usage_records (log_timestamp, source, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd, file_path, device_id)
				 VALUES (NULL, ?, 'm1', ?, 0, 0, ?, ?, '/null.jsonl', ?)`,
				r.src, r.in, r.out, r.cost, r.dev,
			); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := database.InsertUsageWithTime(
			model.TokenUsage{Source: r.src, Model: "m1", InputTokens: r.in, OutputTokens: r.out, UUID: "ts-" + string(rune('a'+i))},
			r.cost, r.at, "/f.jsonl", r.dev,
		); err != nil {
			t.Fatal(err)
		}
	}

	got, err := database.QueryTokenSourceSummaries(since, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 sources for dev1, got %+v", got)
	}
	// Claude Code: 24h = 330 + 440 = 770; total = 110 + 220 + 330 + 440 + 55 = 1155; cost = 10.5
	if got[0].Source != "Claude Code" || got[0].Tokens24h != 770 || got[0].TokensTotal != 1155 || math.Abs(got[0].CostTotal-10.5) > 1e-9 {
		t.Fatalf("unexpected Claude Code summary: %+v", got[0])
	}
	// Codex: 24h = 0; total = 550; cost = 5.0
	if got[1].Source != "Codex" || got[1].Tokens24h != 0 || got[1].TokensTotal != 550 || math.Abs(got[1].CostTotal-5.0) > 1e-9 {
		t.Fatalf("unexpected Codex summary: %+v", got[1])
	}
}
