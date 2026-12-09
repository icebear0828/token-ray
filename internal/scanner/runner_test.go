package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/testutil"
)

func makeClaudeUsageLine(ts time.Time, uuid string, inputTokens int) string {
	return fmt.Sprintf(
		`{"uuid":"%s","timestamp":"%s","message":{"model":"claude-opus-4-7","type":"message","role":"assistant","content":[],"usage":{"input_tokens":%d,"cache_read_input_tokens":0,"output_tokens":50}}}`,
		uuid,
		ts.UTC().Format(time.RFC3339Nano),
		inputTokens,
	) + "\n"
}

func TestRunnerSkipsColdFilesOnFastTicks(t *testing.T) {
	database := testutil.NewTestDB(t)
	calc := testutil.NewTestCalc(t)
	sink := source.NewDBSink(database, calc, "local", nil)

	dir := t.TempDir()
	now := time.Now().UTC()
	oldTime := now.Add(-48 * time.Hour)

	hotFile := filepath.Join(dir, "hot.jsonl")
	if err := os.WriteFile(hotFile, []byte(makeClaudeUsageLine(now, "hot-1", 100)), 0644); err != nil {
		t.Fatal(err)
	}

	coldFiles := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		p := filepath.Join(dir, fmt.Sprintf("cold-%d.jsonl", i))
		if err := os.WriteFile(p, []byte(makeClaudeUsageLine(oldTime, fmt.Sprintf("cold-%d", i), 100)), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
		coldFiles = append(coldFiles, p)
	}

	var mu sync.Mutex
	statCounts := make(map[string]int)
	r := &Runner{
		Dirs:         func() []string { return []string{dir} },
		Parser:       defaultParser{},
		FullInterval: time.Hour,
		HotWindow:    24 * time.Hour,
		ColdInterval: time.Hour,
		statHook: func(path string) {
			mu.Lock()
			statCounts[path]++
			mu.Unlock()
		},
	}

	ctx := context.Background()
	// Tick 1: initial full + cold sweep indexes all 11 files.
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("initial scan: %v", err)
	}

	// Reset stat counters before fast tick.
	mu.Lock()
	statCounts = make(map[string]int)
	mu.Unlock()

	// Append to hot file and run fast tick.
	f, err := os.OpenFile(hotFile, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(makeClaudeUsageLine(now, "hot-2", 250)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("fast scan: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if statCounts[hotFile] != 1 {
		t.Fatalf("expected hot file stat'd once on fast tick, got %d", statCounts[hotFile])
	}
	for _, p := range coldFiles {
		if statCounts[p] != 0 {
			t.Fatalf("expected cold file %s to be skipped on fast tick, got %d stats", p, statCounts[p])
		}
	}

	// Verify the appended record was ingested.
	_, input, _, _, _, err := database.QueryPeriodStatsAll("", "")
	if err != nil {
		t.Fatal(err)
	}
	// 10 cold * 100 + hot-1 (100) + hot-2 (250) = 1350
	if input != 1350 {
		t.Fatalf("expected 1350 total input tokens, got %d", input)
	}
}

func TestRunnerPromotesResetColdFileViaOffsetVersion(t *testing.T) {
	database := testutil.NewTestDB(t)
	calc := testutil.NewTestCalc(t)
	sink := source.NewDBSink(database, calc, "local", nil)

	dir := t.TempDir()
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	coldFile := filepath.Join(dir, "cold.jsonl")
	if err := os.WriteFile(coldFile, []byte(makeClaudeUsageLine(oldTime, "cold-1", 100)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(coldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		Dirs:         func() []string { return []string{dir} },
		Parser:       defaultParser{},
		FullInterval: time.Hour,
		HotWindow:    24 * time.Hour,
		ColdInterval: time.Hour,
	}

	ctx := context.Background()
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("initial scan: %v", err)
	}

	// Append a new record while keeping old mtime, then reset offset (like migration backfill).
	f, err := os.OpenFile(coldFile, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(makeClaudeUsageLine(oldTime.Add(time.Minute), "cold-2", 300)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(coldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	if _, err := database.ResetOffset(coldFile); err != nil {
		t.Fatal(err)
	}

	// Fast tick should detect OffsetVersion bump + zero offset and rescan immediately.
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("fast scan after reset: %v", err)
	}

	_, input, _, _, _, err := database.QueryPeriodStatsAll("", "")
	if err != nil {
		t.Fatal(err)
	}
	if input != 400 {
		t.Fatalf("expected 400 total input tokens after reset promotion, got %d", input)
	}
}

func TestRunnerDiscoversNewFileAndColdSweepCatchesBackdatedAppend(t *testing.T) {
	database := testutil.NewTestDB(t)
	calc := testutil.NewTestCalc(t)
	sink := source.NewDBSink(database, calc, "local", nil)

	dir := t.TempDir()
	now := time.Now().UTC()
	oldTime := now.Add(-48 * time.Hour)

	coldFile := filepath.Join(dir, "cold.jsonl")
	if err := os.WriteFile(coldFile, []byte(makeClaudeUsageLine(oldTime, "c-1", 100)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(coldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		Dirs:         func() []string { return []string{dir} },
		Parser:       defaultParser{},
		FullInterval: 20 * time.Millisecond,
		HotWindow:    24 * time.Hour,
		ColdInterval: 80 * time.Millisecond,
	}

	ctx := context.Background()
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("initial scan: %v", err)
	}

	// Create a brand new file; wait past FullInterval (before ColdInterval).
	newFile := filepath.Join(dir, "brand-new.jsonl")
	if err := os.WriteFile(newFile, []byte(makeClaudeUsageLine(now, "n-1", 200)), 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("discovery walk: %v", err)
	}

	_, input, _, _, _, err := database.QueryPeriodStatsAll("", "")
	if err != nil {
		t.Fatal(err)
	}
	if input != 300 {
		t.Fatalf("expected 300 after discovery walk, got %d", input)
	}

	// Append to cold file and backdate its mtime so it stays cold; wait past ColdInterval.
	f, err := os.OpenFile(coldFile, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(makeClaudeUsageLine(oldTime.Add(time.Minute), "c-2", 400)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(coldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	time.Sleep(70 * time.Millisecond)
	if err := r.Scan(ctx, sink); err != nil {
		t.Fatalf("cold sweep: %v", err)
	}

	_, input, _, _, _, err = database.QueryPeriodStatsAll("", "")
	if err != nil {
		t.Fatal(err)
	}
	if input != 700 {
		t.Fatalf("expected 700 after cold sweep, got %d", input)
	}
}
