package db

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ai-flight-dashboard/internal/model"
)

func TestReadPoolEnforcesQueryOnlyAndPragmasOnAllConnections(t *testing.T) {
	database, err := New(filepath.Join(t.TempDir(), "pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if database.readConn == nil || database.readConn == database.conn {
		t.Fatal("expected file-backed DB to open a separate readConn pool")
	}

	// Verify write fails on readConn due to PRAGMA query_only=ON.
	if _, err := database.readConn.Exec("CREATE TABLE should_fail (id INTEGER)"); err == nil {
		t.Fatal("expected write statement on readConn to fail with query_only=ON")
	}

	// Open 4 concurrent read transactions to force all 4 pooled connections to initialize
	// and verify every single one received the connection hook PRAGMAs.
	const conns = 4
	ready := make(chan struct{}, conns)
	release := make(chan struct{})
	errCh := make(chan error, conns)
	var wg sync.WaitGroup
	wg.Add(conns)
	for i := 0; i < conns; i++ {
		go func() {
			defer wg.Done()
			tx, err := database.readConn.Begin()
			if err != nil {
				errCh <- err
				return
			}
			defer tx.Rollback()

			var queryOnly, tempStore, cacheSize, busyTimeout int
			if err := tx.QueryRow("PRAGMA query_only").Scan(&queryOnly); err != nil {
				errCh <- err
				return
			}
			if err := tx.QueryRow("PRAGMA temp_store").Scan(&tempStore); err != nil {
				errCh <- err
				return
			}
			if err := tx.QueryRow("PRAGMA cache_size").Scan(&cacheSize); err != nil {
				errCh <- err
				return
			}
			if err := tx.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
				errCh <- err
				return
			}
			ready <- struct{}{}
			<-release

			if queryOnly != 1 {
				t.Errorf("expected query_only=1 on reader conn, got %d", queryOnly)
			}
			if tempStore != 2 {
				t.Errorf("expected temp_store=2 (MEMORY) on reader conn, got %d", tempStore)
			}
			if cacheSize != -64000 {
				t.Errorf("expected cache_size=-64000 on reader conn, got %d", cacheSize)
			}
			if busyTimeout != 5000 {
				t.Errorf("expected busy_timeout=5000 on reader conn, got %d", busyTimeout)
			}
		}()
	}
	for i := 0; i < conns; i++ {
		<-ready
	}
	close(release)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestInMemoryDBSharesConnectionPool(t *testing.T) {
	for _, dsn := range []string{
		":memory:",
		"file:memdb_pool_test?mode=memory&cache=shared",
	} {
		t.Run(dsn, func(t *testing.T) {
			database, err := New(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()

			if database.readConn != database.conn {
				t.Fatalf("expected in-memory DSN %q to share write conn for reads", dsn)
			}
			now := time.Now().UTC()
			if err := database.InsertUsageWithTime(
				model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", InputTokens: 100, OutputTokens: 50, UUID: "mem-1"},
				1.25, now, "/mem.jsonl", "local",
			); err != nil {
				t.Fatal(err)
			}
			devices, err := database.QueryDevices()
			if err != nil {
				t.Fatal(err)
			}
			if len(devices) != 1 || devices[0] != "local" {
				t.Fatalf("unexpected devices from in-memory DB: %+v", devices)
			}
		})
	}
}

func TestBoundedQueryStatsSinceUsesColdRollupIndexes(t *testing.T) {
	database, err := New(filepath.Join(t.TempDir(), "plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cases := []struct {
		name      string
		deviceID  string
		source    string
		wantIndex string
	}{
		{"no_filter", "", "", "sqlite_autoindex_usage_hourly_rollups_1"},
		{"device_only", "local", "", "idx_usage_hourly_rollups_device_hour"},
		{"source_only", "", "Claude Code", "idx_usage_hourly_rollups_source_hour"},
		{"device_and_source", "local", "Claude Code", "idx_usage_hourly_rollups_"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query, args := buildQueryStatsSinceSQL(time.Now().UTC().Add(-24*time.Hour), tc.deviceID, tc.source)
			rows, err := database.readConn.Query("EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()

			var details []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			plan := strings.Join(details, "\n")
			if !strings.Contains(plan, tc.wantIndex) {
				t.Fatalf("expected query plan to use %s, got:\n%s", tc.wantIndex, plan)
			}
		})
	}
}

func TestSupersedeUUIDPrefixUsesDeviceUUIDIndexAndRespectsPrefixBounds(t *testing.T) {
	database, err := New(filepath.Join(t.TempDir(), "prefix_idx.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// 1. Verify EXPLAIN QUERY PLAN uses partial index idx_usage_device_uuid.
	query, args := buildSupersedeUUIDPrefixSQL("2026-12-07T00:00:00.000000000Z", "Antigravity", "agy://c1", "mac", "agy:c1:")
	rows, err := database.readConn.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	rows.Close()
	plan := strings.Join(details, "\n")
	if !strings.Contains(plan, "idx_usage_device_uuid") {
		t.Fatalf("expected SupersedeUsageBySourceFilePathDeviceUUIDPrefix to use idx_usage_device_uuid, got:\n%s", plan)
	}

	// 2. Verify exact prefix bounds (matches agy:c1:0 / agy:c1:99; does NOT match agy:c1; or agy:c10:0 or remote).
	now := time.Now().UTC()
	for _, r := range []struct {
		uuid, path, dev string
		in              int
	}{
		{"agy:c1:0", "agy://c1", "mac", 100},
		{"agy:c1:99", "agy://c1", "mac", 200},
		{"agy:c1;0", "agy://c1", "mac", 300},
		{"agy:c10:0", "agy://c1", "mac", 400},
		{"agy:c1:0", "agy://c1", "remote", 500},
	} {
		if err := database.InsertUsageWithTime(model.TokenUsage{
			Source: "Antigravity", Model: "gemini-3.8-flash", InputTokens: r.in, OutputTokens: 10, UUID: r.uuid,
		}, 1.00, now, r.path, r.dev); err != nil {
			t.Fatal(err)
		}
	}

	n, err := database.SupersedeUsageBySourceFilePathDeviceUUIDPrefix("Antigravity", "agy://c1", "mac", "agy:c1:")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected exactly 2 matching agy:c1: rows superseded, got %d", n)
	}

	// Verify Tx path uses same indexed helper (test with 0xFF trailing byte fallback too).
	if err := database.InsertUsageWithTime(model.TokenUsage{
		Source: "Antigravity", Model: "gemini-3.8-flash", InputTokens: 50, OutputTokens: 5, UUID: "\xff\xff:1",
	}, 0.10, now, "agy://ff", "mac"); err != nil {
		t.Fatal(err)
	}
	if err := database.RunInTx(func(tx *Tx) error {
		txN, err := tx.SupersedeUsageBySourceFilePathDeviceUUIDPrefix("Antigravity", "agy://ff", "mac", "\xff\xff")
		if err != nil {
			return err
		}
		if txN != 1 {
			t.Fatalf("expected 1 superseded row for 0xFF fallback, got %d", txN)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Remaining active mac input = 300 (agy:c1;0) + 400 (agy:c10:0) = 700.
	_, macIn, _, _, _, err := database.QueryPeriodStatsAll("mac", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if macIn != 700 {
		t.Fatalf("expected non-matching sibling prefixes intact (700), got %d", macIn)
	}
}
