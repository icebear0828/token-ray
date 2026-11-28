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

func TestBoundedQueryStatsSinceUsesTimeRangeIndex(t *testing.T) {
	database, err := New(filepath.Join(t.TempDir(), "plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	since := formatLogTimestamp(time.Now().UTC().Add(-24 * time.Hour))
	cases := []struct {
		name      string
		deviceID  string
		source    string
		wantIndex string
	}{
		{"no_filter", "", "", "idx_usage_active_log_jd"},
		{"device_only", "local", "", "idx_usage_active_device_log_jd"},
		{"source_only", "", "Claude Code", "idx_usage_active_source_log_jd"},
		{"device_and_source", "local", "Claude Code", "idx_usage_active_device_source_log_jd"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query, args := buildQueryStatsSinceSQL(time.Now().UTC().Add(-24*time.Hour), tc.deviceID, tc.source)
			_ = since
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
			if strings.Contains(plan, "idx_usage_active_source_model") {
				t.Fatalf("bounded QueryStatsSince must not scan idx_usage_active_source_model:\n%s", plan)
			}
		})
	}
}
