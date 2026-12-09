package db_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
)

func TestAllOffsets(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if err := database.SetOffset("/a.jsonl", 10); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOffset("/b.jsonl", 20); err != nil {
		t.Fatal(err)
	}

	offsets, err := database.AllOffsets()
	if err != nil {
		t.Fatal(err)
	}
	if len(offsets) != 2 || offsets["/a.jsonl"] != 10 || offsets["/b.jsonl"] != 20 {
		t.Fatalf("unexpected offsets: %v", offsets)
	}
}

func TestRunInTxCommitsAndRollsBack(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	if err := database.RunInTx(func(tx *db.Tx) error {
		return tx.SetOffset("/committed.jsonl", 7)
	}); err != nil {
		t.Fatal(err)
	}
	offset, err := database.GetOffset("/committed.jsonl")
	if err != nil || offset != 7 {
		t.Fatalf("expected committed offset 7, got %d err=%v", offset, err)
	}

	wantErr := errors.New("boom")
	err = database.RunInTx(func(tx *db.Tx) error {
		if err := tx.SetOffset("/rolled-back.jsonl", 9); err != nil {
			return err
		}
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	offset, err = database.GetOffset("/rolled-back.jsonl")
	if err != nil || offset != 0 {
		t.Fatalf("expected rollback to discard offset, got %d err=%v", offset, err)
	}
}

func TestStartupExistenceChecks(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	needsBackfill, err := database.HasRecordsNeedingProjectBackfill()
	if err != nil {
		t.Fatal(err)
	}
	if needsBackfill {
		t.Fatal("clean empty DB should not need project backfill")
	}

	hasZeroCost, err := database.HasZeroCostUsageRecords()
	if err != nil {
		t.Fatal(err)
	}
	if hasZeroCost {
		t.Fatal("clean empty DB should not have zero-cost records")
	}

	now := time.Now().UTC()
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", Project: "token-ray", InputTokens: 100, OutputTokens: 50, UUID: "clean-1"},
		1.25, now, "/Users/c/.claude/projects/token-ray/s.jsonl", "local",
	); err != nil {
		t.Fatal(err)
	}

	needsBackfill, err = database.HasRecordsNeedingProjectBackfill()
	if err != nil || needsBackfill {
		t.Fatalf("clean attributed DB should return false, got %v err=%v", needsBackfill, err)
	}
	hasZeroCost, err = database.HasZeroCostUsageRecords()
	if err != nil || hasZeroCost {
		t.Fatalf("fully priced DB should return false, got %v err=%v", hasZeroCost, err)
	}

	// Zero-token $0 row should not trigger HasZeroCostUsageRecords.
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", Project: "token-ray", UUID: "zero-tok"},
		0, now, "/Users/c/.claude/projects/token-ray/z.jsonl", "local",
	); err != nil {
		t.Fatal(err)
	}
	hasZeroCost, err = database.HasZeroCostUsageRecords()
	if err != nil || hasZeroCost {
		t.Fatalf("zero-token row should not trigger HasZeroCostUsageRecords, got %v err=%v", hasZeroCost, err)
	}

	// Active Default-project row with file_path triggers HasRecordsNeedingProjectBackfill.
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", Project: "Default", InputTokens: 100, OutputTokens: 50, UUID: "needs-proj"},
		1.0, now, "/Users/c/.claude/projects/alpha/s.jsonl", "local",
	); err != nil {
		t.Fatal(err)
	}
	needsBackfill, err = database.HasRecordsNeedingProjectBackfill()
	if err != nil || !needsBackfill {
		t.Fatalf("expected HasRecordsNeedingProjectBackfill=true, got %v err=%v", needsBackfill, err)
	}

	// Active non-zero-token $0 row triggers HasZeroCostUsageRecords.
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", Project: "token-ray", InputTokens: 1000, OutputTokens: 100, UUID: "needs-cost"},
		0, now, "/Users/c/.claude/projects/token-ray/c.jsonl", "local",
	); err != nil {
		t.Fatal(err)
	}
	hasZeroCost, err = database.HasZeroCostUsageRecords()
	if err != nil || !hasZeroCost {
		t.Fatalf("expected HasZeroCostUsageRecords=true, got %v err=%v", hasZeroCost, err)
	}
}

func TestOffsetCacheConsistencyAndConcurrency(t *testing.T) {
	database, err := db.New(filepath.Join(t.TempDir(), "offsets-cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// Prime cache with initial reads.
	if off, err := database.GetOffset("/missing.jsonl"); err != nil || off != 0 {
		t.Fatalf("expected 0 for missing offset, got %d err=%v", off, err)
	}
	v0 := database.OffsetVersion()

	if err := database.SetOffset("/a/one.jsonl", 100); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOffset("/a/two.jsonl", 200); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOffset("migration:test-sentinel", 1); err != nil {
		t.Fatal(err)
	}
	if v1 := database.OffsetVersion(); v1 <= v0 {
		t.Fatalf("expected OffsetVersion to advance after writes: v0=%d v1=%d", v0, v1)
	}

	// Migration keys are readable via GetOffset but excluded from AllOffsets and ListKnownFiles.
	if m, err := database.GetOffset("migration:test-sentinel"); err != nil || m != 1 {
		t.Fatalf("expected migration sentinel 1, got %d err=%v", m, err)
	}
	all, err := database.AllOffsets()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all["/a/one.jsonl"] != 100 || all["/a/two.jsonl"] != 200 {
		t.Fatalf("unexpected AllOffsets: %v", all)
	}
	// Mutating caller's map must not pollute DB cache.
	all["/a/one.jsonl"] = 999999
	if off, err := database.GetOffset("/a/one.jsonl"); err != nil || off != 100 {
		t.Fatalf("caller map mutation leaked into cache: got %d err=%v", off, err)
	}

	known, err := database.ListKnownFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(known) != 2 || known[0] != "/a/one.jsonl" || known[1] != "/a/two.jsonl" {
		t.Fatalf("unexpected ListKnownFiles: %v", known)
	}

	// ResetOffset updates cache.
	if _, err := database.ResetOffset("/a/one.jsonl"); err != nil {
		t.Fatal(err)
	}
	if off, err := database.GetOffset("/a/one.jsonl"); err != nil || off != 0 {
		t.Fatalf("expected reset offset 0, got %d err=%v", off, err)
	}

	// ResetOffsetsLike invalidates and reloads accurately.
	if _, err := database.ResetOffsetsLike("/a/%"); err != nil {
		t.Fatal(err)
	}
	if off, err := database.GetOffset("/a/two.jsonl"); err != nil || off != 0 {
		t.Fatalf("expected LIKE reset offset 0, got %d err=%v", off, err)
	}

	// RunInTx commit updates cache; rollback leaves cache unchanged.
	if err := database.RunInTx(func(tx *db.Tx) error {
		return tx.SetOffset("/tx/ok.jsonl", 321)
	}); err != nil {
		t.Fatal(err)
	}
	if off, err := database.GetOffset("/tx/ok.jsonl"); err != nil || off != 321 {
		t.Fatalf("expected tx committed offset 321, got %d err=%v", off, err)
	}
	_ = database.RunInTx(func(tx *db.Tx) error {
		_ = tx.SetOffset("/tx/ok.jsonl", 999)
		_ = tx.SetOffset("/tx/rolled.jsonl", 555)
		return errors.New("rollback")
	})
	if off, err := database.GetOffset("/tx/ok.jsonl"); err != nil || off != 321 {
		t.Fatalf("rollback corrupted cached offset: got %d err=%v", off, err)
	}
	if off, err := database.GetOffset("/tx/rolled.jsonl"); err != nil || off != 0 {
		t.Fatalf("rollback leaked new offset: got %d err=%v", off, err)
	}

	// RawExec invalidates cache.
	if err := database.RawExec("UPDATE scan_offsets SET byte_offset = 777 WHERE file_path = ?", "/tx/ok.jsonl"); err != nil {
		t.Fatal(err)
	}
	if off, err := database.GetOffset("/tx/ok.jsonl"); err != nil || off != 777 {
		t.Fatalf("RawExec did not invalidate cache: got %d err=%v", off, err)
	}

	// Concurrent reads and writes under -race.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key := fmt.Sprintf("/concurrent/%d.jsonl", id)
			for i := 1; i <= 25; i++ {
				if err := database.SetOffset(key, int64(i)); err != nil {
					t.Errorf("SetOffset: %v", err)
					return
				}
				if _, err := database.GetOffset(key); err != nil {
					t.Errorf("GetOffset: %v", err)
					return
				}
				if i%5 == 0 {
					if _, err := database.AllOffsets(); err != nil {
						t.Errorf("AllOffsets: %v", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()

	for g := 0; g < 6; g++ {
		key := fmt.Sprintf("/concurrent/%d.jsonl", g)
		if off, err := database.GetOffset(key); err != nil || off != 25 {
			t.Fatalf("final concurrent offset for %s = %d (err=%v), want 25", key, off, err)
		}
	}
}

func BenchmarkAllOffsets5000(b *testing.B) {
	database, err := db.New(filepath.Join(b.TempDir(), "bench-offsets.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close()

	if err := database.RunInTx(func(tx *db.Tx) error {
		for i := 0; i < 5000; i++ {
			if err := tx.SetOffset(fmt.Sprintf("/Users/c/.claude/projects/p-%d/session-%d.jsonl", i%50, i), int64(1024+i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	// Warm once.
	if _, err := database.AllOffsets(); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m, err := database.AllOffsets()
		if err != nil || len(m) != 5000 {
			b.Fatalf("len=%d err=%v", len(m), err)
		}
	}
}

func BenchmarkGetOffset5000(b *testing.B) {
	database, err := db.New(filepath.Join(b.TempDir(), "bench-get-offset.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close()

	if err := database.RunInTx(func(tx *db.Tx) error {
		for i := 0; i < 5000; i++ {
			if err := tx.SetOffset(fmt.Sprintf("/Users/c/.claude/projects/p-%d/session-%d.jsonl", i%50, i), int64(1024+i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	target := "/Users/c/.claude/projects/p-25/session-2525.jsonl"
	if _, err := database.GetOffset(target); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v, err := database.GetOffset(target)
		if err != nil || v != 1024+2525 {
			b.Fatalf("v=%d err=%v", v, err)
		}
	}
}
