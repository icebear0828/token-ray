package source_test

import (
	"errors"
	"testing"
	"time"

	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/testutil"
)

func sampleUsage(uuid string) model.TokenUsage {
	return model.TokenUsage{
		Source:       "Antigravity",
		Model:        "gemini-3-flash",
		Project:      "token",
		InputTokens:  1000,
		OutputTokens: 200,
		Timestamp:    time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		UUID:         uuid,
	}
}

func TestDBSinkRunInTxBatchesOnBatchCommit(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	var events []string
	var batchCounts []int
	notifyCount := 0

	sink := source.NewDBSink(database, calc, "dev-1", func(u model.TokenUsage) {
		notifyCount++
		events = append(events, "notify:"+u.UUID)
	})
	sink.SetOnBatchCommit(func(count int) {
		batchCounts = append(batchCounts, count)
		events = append(events, "commit")
	})

	err := sink.RunInTx(func(txSink source.Sink) error {
		for _, id := range []string{"u1", "u2", "u3", "u4", "u5"} {
			if err := txSink.Emit(sampleUsage(id), "agy://conv-1"); err != nil {
				return err
			}
		}
		return txSink.SetOffset("agy:conv-1:gmCount", 5)
	})
	if err != nil {
		t.Fatalf("RunInTx failed: %v", err)
	}

	if len(batchCounts) != 1 || batchCounts[0] != 5 {
		t.Fatalf("expected onBatchCommit called once with count 5, got %v", batchCounts)
	}
	if notifyCount != 5 {
		t.Fatalf("expected 5 notify calls, got %d", notifyCount)
	}
	if len(events) != 6 || events[0] != "commit" {
		t.Fatalf("expected onBatchCommit to fire before notify callbacks, got order %v", events)
	}
}

func TestDBSinkRunInTxRollbackSkipsCallbacks(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	batchCalls := 0
	notifyCalls := 0
	sink := source.NewDBSink(database, calc, "dev-1", func(model.TokenUsage) {
		notifyCalls++
	})
	sink.SetOnBatchCommit(func(int) {
		batchCalls++
	})

	boom := errors.New("boom")
	err := sink.RunInTx(func(txSink source.Sink) error {
		if err := txSink.Emit(sampleUsage("rollback-1"), "agy://conv-rb"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
	if batchCalls != 0 || notifyCalls != 0 {
		t.Fatalf("expected 0 callbacks on rollback, got batch=%d notify=%d", batchCalls, notifyCalls)
	}
}

func TestDBSinkRunInTxOffsetOnlySkipsOnBatchCommit(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	batchCalls := 0
	sink := source.NewDBSink(database, calc, "dev-1", nil)
	sink.SetOnBatchCommit(func(int) {
		batchCalls++
	})

	err := sink.RunInTx(func(txSink source.Sink) error {
		return txSink.SetOffset("agy:empty:gmCount", 3)
	})
	if err != nil {
		t.Fatalf("RunInTx failed: %v", err)
	}
	if batchCalls != 0 {
		t.Fatalf("expected 0 onBatchCommit calls for offset-only tx, got %d", batchCalls)
	}
	got, err := sink.Offset("agy:empty:gmCount")
	if err != nil || got != 3 {
		t.Fatalf("expected persisted offset 3, got %d (err=%v)", got, err)
	}
}

func TestDBSinkEmitCallsOnBatchCommitBeforeNotify(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	var order []string
	var lastCount int
	sink := source.NewDBSink(database, calc, "dev-1", func(model.TokenUsage) {
		order = append(order, "notify")
	})
	sink.SetOnBatchCommit(func(count int) {
		lastCount = count
		order = append(order, "commit")
	})

	if err := sink.Emit(sampleUsage("single-1"), "agy://single"); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	if lastCount != 1 {
		t.Fatalf("expected onBatchCommit count 1, got %d", lastCount)
	}
	if len(order) != 2 || order[0] != "commit" || order[1] != "notify" {
		t.Fatalf("expected [commit notify], got %v", order)
	}
}

func TestDBSinkSupersedeCallsOnBatchCommitOnlyWhenRowsAffected(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	var batchCounts []int
	sink := source.NewDBSink(database, calc, "dev-1", nil)
	if err := sink.Emit(sampleUsage("codex:row-1"), "/tmp/logs.sqlite"); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}

	sink.SetOnBatchCommit(func(count int) {
		batchCounts = append(batchCounts, count)
	})

	n, err := sink.Supersede("Antigravity", "/tmp/logs.sqlite", "dev-1", "codex:")
	if err != nil {
		t.Fatalf("Supersede failed: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 superseded row, got %d", n)
	}
	if len(batchCounts) != 1 || batchCounts[0] != 1 {
		t.Fatalf("expected onBatchCommit [1], got %v", batchCounts)
	}

	// Second call affects 0 rows -> must not fire onBatchCommit.
	n, err = sink.Supersede("Antigravity", "/tmp/logs.sqlite", "dev-1", "codex:")
	if err != nil {
		t.Fatalf("second Supersede failed: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 superseded rows on second call, got %d", n)
	}
	if len(batchCounts) != 1 {
		t.Fatalf("expected no extra onBatchCommit call, got %v", batchCounts)
	}
}

func TestDBSinkRunInTxSupersedeTriggersOnBatchCommit(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	sink := source.NewDBSink(database, calc, "dev-1", nil)
	if err := sink.Emit(sampleUsage("codex:tx-row-1"), "/tmp/logs.sqlite"); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}

	var batchCounts []int
	sink.SetOnBatchCommit(func(count int) {
		batchCounts = append(batchCounts, count)
	})

	err := sink.RunInTx(func(txSink source.Sink) error {
		n, err := txSink.Supersede("Antigravity", "/tmp/logs.sqlite", "dev-1", "codex:")
		if err != nil {
			return err
		}
		if n != 1 {
			t.Fatalf("expected 1 superseded row in tx, got %d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunInTx failed: %v", err)
	}
	if len(batchCounts) != 1 || batchCounts[0] != 1 {
		t.Fatalf("expected onBatchCommit [1], got %v", batchCounts)
	}
}

func TestDBSinkPersistsModelVariantMetadata(t *testing.T) {
	database, calc := testutil.NewTestDBAndCalc(t)

	sink := source.NewDBSink(database, calc, "dev-1", nil)
	u := sampleUsage("agy:conv:1")
	u.Model = "gemini-3.8-flash"
	u.RawModel = "gemini-3.8-flash-n"
	u.ModelEnum = "MODEL_PLACEHOLDER_M319"

	if err := sink.RunInTx(func(txSink source.Sink) error {
		return txSink.Emit(u, "agy-db://conv")
	}); err != nil {
		t.Fatalf("RunInTx emit failed: %v", err)
	}

	variants, err := database.QueryModelVariantsSince(time.Time{}, "dev-1", "Antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if len(variants) != 1 {
		t.Fatalf("expected 1 variant group persisted through DBSink, got %+v", variants)
	}
}
