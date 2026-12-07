package agyscanner

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"ai-flight-dashboard/internal/antigravity"
	"ai-flight-dashboard/internal/calculator"
	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/testutil"
)

func newInMemoryDBAndCalc(t *testing.T) (*db.DB, *calculator.Calculator) {
	t.Helper()
	database, err := db.New(":memory:")
	if err != nil {
		t.Fatalf("db.New(:memory:): %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database, testutil.NewTestCalc(t)
}

type convDBFixtureRow struct {
	idx      int
	spec     pbGenMetaSpec
	stepTS   time.Time
	omitStep bool
}

func createConvDBFixture(t *testing.T, dbPath string, rows []convDBFixtureRow, workspaceURI string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	if _, err := conn.Exec(`PRAGMA synchronous=OFF; PRAGMA journal_mode=OFF;`); err != nil {
		t.Fatalf("pragma fixture db: %v", err)
	}

	tx, err := conn.Begin()
	if err != nil {
		t.Fatalf("begin fixture tx: %v", err)
	}
	schema := `
		CREATE TABLE IF NOT EXISTS steps (
			idx INTEGER PRIMARY KEY,
			step_type INTEGER NOT NULL DEFAULT 0,
			status INTEGER NOT NULL DEFAULT 0,
			metadata BLOB
		);
		CREATE TABLE IF NOT EXISTS gen_metadata (
			idx INTEGER PRIMARY KEY,
			data BLOB,
			size INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS trajectory_metadata_blob (
			id TEXT PRIMARY KEY,
			data BLOB
		);
	`
	if _, err := tx.Exec(schema); err != nil {
		_ = tx.Rollback()
		t.Fatalf("create fixture schema: %v", err)
	}

	insertConvDBRowsTx(t, tx, rows)

	if workspaceURI != "" {
		blob := pbBuildTrajectoryMetadataBlob(workspaceURI, workspaceURI)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO trajectory_metadata_blob (id, data) VALUES ('main', ?)`, blob); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert trajectory_metadata_blob: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit fixture tx: %v", err)
	}
}

func insertConvDBRowsTx(t *testing.T, tx *sql.Tx, rows []convDBFixtureRow) {
	t.Helper()
	for _, r := range rows {
		gmBlob := pbBuildGenMetadata(r.spec)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO gen_metadata (idx, data, size) VALUES (?, ?, ?)`, r.idx, gmBlob, len(gmBlob)); err != nil {
			t.Fatalf("insert gen_metadata[%d]: %v", r.idx, err)
		}
		if !r.omitStep && len(r.spec.stepIndices) > 0 && !r.stepTS.IsZero() {
			stepBlob := pbBuildStepMetadata(r.stepTS)
			if _, err := tx.Exec(`INSERT OR REPLACE INTO steps (idx, metadata) VALUES (?, ?)`, r.spec.stepIndices[0], stepBlob); err != nil {
				t.Fatalf("insert steps[%d]: %v", r.spec.stepIndices[0], err)
			}
		}
	}
}

func insertConvDBRows(t *testing.T, conn *sql.DB, rows []convDBFixtureRow) {
	t.Helper()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatalf("begin insert tx: %v", err)
	}
	insertConvDBRowsTx(t, tx, rows)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit insert tx: %v", err)
	}
}

func TestSQLiteReadOnlyURI(t *testing.T) {
	uNoWAL := sqliteReadOnlyURI("/tmp/dir/conv.db", false)
	if !strings.Contains(uNoWAL, "mode=ro") || !strings.Contains(uNoWAL, "immutable=1") {
		t.Errorf("no-WAL URI = %q, want mode=ro&immutable=1", uNoWAL)
	}
	uWithWAL := sqliteReadOnlyURI("/tmp/dir/conv.db", true)
	if !strings.Contains(uWithWAL, "mode=ro") || !strings.Contains(uWithWAL, "_busy_timeout=1000") || strings.Contains(uWithWAL, "immutable=1") {
		t.Errorf("WAL URI = %q, want mode=ro&_busy_timeout=1000 without immutable=1", uWithWAL)
	}
	uSpecial := sqliteReadOnlyURI("/tmp/my #1?%dir/conv.db", false)
	if !strings.Contains(uSpecial, "%23") || !strings.Contains(uSpecial, "%3F") || !strings.Contains(uSpecial, "%25") {
		t.Errorf("special chars not escaped in URI: %q", uSpecial)
	}
}

func TestParseConvDBVariantMetadataAndNormalization(t *testing.T) {
	dir := t.TempDir()
	cascadeID := "conv-variants-001"
	dbPath := filepath.Join(dir, cascadeID+".db")

	baseTS := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	rows := []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{1, 2},
				inputTokens:   1000,
				outputTokens:  200,
				cacheRead:     4000,
				d11Sec:        1,
				d11Nanos:      500_000_000,
				d12Sec:        0,
				d12Nanos:      750_000_000,
				responseModel: "gemini-3.8-flash-n",
				displayName:   "Gemini 3.8 Flash (Medium)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M319"},
			},
			stepTS: baseTS,
		},
		{
			idx: 1,
			spec: pbGenMetaSpec{
				stepIndices:   []int{4},
				inputTokens:   500,
				outputTokens:  100,
				cacheRead:     1500,
				d11Sec:        2,
				d12Sec:        1,
				responseModel: "gemini-3.8-flash-n",
				displayName:   "", // empty displayName -> normalize responseModel
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M319"},
			},
			stepTS: baseTS.Add(10 * time.Second),
		},
		{
			idx: 2,
			spec: pbGenMetaSpec{
				stepIndices:   []int{7},
				inputTokens:   300,
				outputTokens:  50,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M535"},
			},
			stepTS: baseTS.Add(20 * time.Second),
		},
		{
			idx: 3,
			spec: pbGenMetaSpec{
				stepIndices:   []int{10},
				inputTokens:   400,
				outputTokens:  80,
				responseModel: "gemini-flash-worker-agy",
				displayName:   "Gemini 4 Hydrogen (Orchestrator)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M669"},
			},
			stepTS: baseTS.Add(30 * time.Second),
		},
		{
			idx: 4,
			spec: pbGenMetaSpec{
				stepIndices:   []int{13},
				inputTokens:   600,
				outputTokens:  120,
				responseModel: "gemini-pro-orchestrator-neon",
				displayName:   "Orchestrator (Neon)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M537"},
			},
			stepTS: baseTS.Add(40 * time.Second),
		},
		{
			idx: 5,
			spec: pbGenMetaSpec{
				stepIndices:   []int{16},
				inputTokens:   700,
				outputTokens:  150,
				responseModel: "claude-opus-5-5-high",
				displayName:   "Claude Opus 5.5 (High)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M402"},
			},
			stepTS: baseTS.Add(50 * time.Second),
		},
		{
			// Zero-token cancelled call -> must be skipped!
			idx: 6,
			spec: pbGenMetaSpec{
				stepIndices: []int{19},
				displayName: "Gemini 4 Neon (XHigh)",
			},
			stepTS: baseTS.Add(60 * time.Second),
		},
		{
			// Missing step_indices -> fallback UUID uses idx (7)
			idx: 7,
			spec: pbGenMetaSpec{
				inputTokens:   250,
				outputTokens:  0, // zero output -> DurationMS & TimedOutputTokens must be 0
				d11Sec:        3,
				responseModel: "gemini-4-carbon",
				displayName:   "Gemini 4 Carbon (High)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M427"},
			},
		},
	}
	createConvDBFixture(t, dbPath, rows, "file:///Users/c/token")

	recs, nextIdx, err := parseConvDB(dbPath, cascadeID, 0, nil)
	if err != nil {
		t.Fatalf("parseConvDB: %v", err)
	}
	if nextIdx != 8 {
		t.Fatalf("nextIdx = %d, want 8", nextIdx)
	}
	if len(recs) != 7 {
		t.Fatalf("len(recs) = %d, want 7 (row 6 skipped)", len(recs))
	}

	// Row 0 checks
	r0 := recs[0]
	if r0.Usage.UUID != "agy:conv-variants-001:1" {
		t.Errorf("r0.UUID = %q, want agy:conv-variants-001:1", r0.Usage.UUID)
	}
	if r0.Usage.Model != "gemini-3.8-flash" || r0.RawModel != "gemini-3.8-flash-n" || r0.ModelEnum != "MODEL_PLACEHOLDER_M319" {
		t.Errorf("r0 model fields mismatch: model=%q raw=%q enum=%q", r0.Usage.Model, r0.RawModel, r0.ModelEnum)
	}
	if r0.Usage.InputTokens != 5000 || r0.Usage.CachedTokens != 4000 || r0.Usage.OutputTokens != 200 {
		t.Errorf("r0 tokens mismatch: in=%d cached=%d out=%d", r0.Usage.InputTokens, r0.Usage.CachedTokens, r0.Usage.OutputTokens)
	}
	if r0.Usage.DurationMS != 2250 || r0.Usage.TimedOutputTokens != 200 {
		t.Errorf("r0 timing mismatch: dur=%d timedOut=%d", r0.Usage.DurationMS, r0.Usage.TimedOutputTokens)
	}
	if !r0.Usage.Timestamp.Equal(baseTS) {
		t.Errorf("r0 timestamp = %v, want %v", r0.Usage.Timestamp, baseTS)
	}
	if r0.Usage.Project != "token" {
		t.Errorf("r0 project = %q, want token (from trajectory_metadata_blob)", r0.Usage.Project)
	}

	// Row 1: empty display_name -> responseModel normalized
	if recs[1].Usage.Model != "gemini-3.8-flash" || recs[1].RawModel != "gemini-3.8-flash-n" {
		t.Errorf("r1 mismatch: model=%q raw=%q", recs[1].Usage.Model, recs[1].RawModel)
	}
	if recs[1].Usage.DurationMS != 3000 || recs[1].Usage.TimedOutputTokens != 100 {
		t.Errorf("r1 timing mismatch: dur=%d timedOut=%d", recs[1].Usage.DurationMS, recs[1].Usage.TimedOutputTokens)
	}

	// Row 2..5 canonical models + preserved raw variants
	wantModels := []struct{ model, raw, enum, uuid string }{
		{"gemini-4-neon", "gemini-4-neon", "MODEL_PLACEHOLDER_M535", "agy:conv-variants-001:7"},
		{"gemini-4-hydrogen", "gemini-flash-worker-agy", "MODEL_PLACEHOLDER_M669", "agy:conv-variants-001:10"},
		{"orchestrator", "gemini-pro-orchestrator-neon", "MODEL_PLACEHOLDER_M537", "agy:conv-variants-001:13"},
		{"claude-opus-5-5", "claude-opus-5-5-high", "MODEL_PLACEHOLDER_M402", "agy:conv-variants-001:16"},
	}
	for i, w := range wantModels {
		got := recs[i+2]
		if got.Usage.Model != w.model || got.RawModel != w.raw || got.ModelEnum != w.enum || got.Usage.UUID != w.uuid {
			t.Errorf("rec[%d] = (model=%q raw=%q enum=%q uuid=%q), want (%q %q %q %q)",
				i+2, got.Usage.Model, got.RawModel, got.ModelEnum, got.Usage.UUID, w.model, w.raw, w.enum, w.uuid)
		}
	}

	// Row 7 (index 6 in recs): empty step_indices fallback UUID uses idx=7, zero output => 0 duration
	rLast := recs[6]
	if rLast.Usage.UUID != "agy:conv-variants-001:7" {
		t.Errorf("rLast.UUID = %q, want agy:conv-variants-001:7", rLast.Usage.UUID)
	}
	if rLast.Usage.DurationMS != 0 || rLast.Usage.TimedOutputTokens != 0 {
		t.Errorf("zero-output row must have 0 duration/timedOutput, got dur=%d timed=%d", rLast.Usage.DurationMS, rLast.Usage.TimedOutputTokens)
	}
}

func TestScanConvDBImmutableNoSidecarFilesOnReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod read-only dir test is unix-specific")
	}
	convDir := t.TempDir()
	cascadeID := "readonly-conv"
	dbPath := filepath.Join(convDir, cascadeID+".db")
	createConvDBFixture(t, dbPath, []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{2},
				inputTokens:   1000,
				outputTokens:  100,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M535"},
			},
			stepTS: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC),
		},
	}, "")

	// Lock directory read-only so any SQLite attempt to create -shm/-wal fails with SQLITE_CANTOPEN(14).
	if err := os.Chmod(convDir, 0555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(convDir, 0755)

	database, calc := newInMemoryDBAndCalc(t)
	sink, ch := newTestSink(t, database, calc, "local")
	s := &Scanner{
		sink:             sink,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil {
		t.Fatalf("Scan on read-only dir failed: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 record, got %d", n)
	}
	u := <-ch
	if u.Model != "gemini-4-neon" || u.UUID != "agy:readonly-conv:2" {
		t.Errorf("unexpected usage: %+v", u)
	}

	// Verify no -wal or -shm sidecars were created.
	if _, err := os.Stat(dbPath + "-wal"); !os.IsNotExist(err) {
		t.Errorf("unexpected -wal file created")
	}
	if _, err := os.Stat(dbPath + "-shm"); !os.IsNotExist(err) {
		t.Errorf("unexpected -shm file created")
	}
}

func TestScanConvDBActiveWALReadsUncheckpointedRows(t *testing.T) {
	cascadeID := "active-wal-conv"

	setupWAL := func(dir string) (*sql.DB, string, int64, error) {
		dbPath := filepath.Join(dir, cascadeID+".db")
		w, err := sql.Open("sqlite3", dbPath)
		if err != nil {
			return nil, "", 0, err
		}
		w.SetMaxOpenConns(1)
		var mode string
		if err := w.QueryRow(`PRAGMA journal_mode=WAL;`).Scan(&mode); err != nil {
			_ = w.Close()
			return nil, "", 0, err
		}
		if strings.ToLower(mode) != "wal" {
			_ = w.Close()
			return nil, "", 0, sql.ErrConnDone
		}
		if _, err := w.Exec(`PRAGMA wal_autocheckpoint=0;`); err != nil {
			_ = w.Close()
			return nil, "", 0, err
		}
		if _, err := w.Exec(`
			CREATE TABLE steps (idx INTEGER PRIMARY KEY, metadata BLOB);
			CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB, size INTEGER NOT NULL DEFAULT 0);
		`); err != nil {
			_ = w.Close()
			return nil, "", 0, err
		}
		if _, err := w.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`); err != nil {
			_ = w.Close()
			return nil, "", 0, err
		}
		insertConvDBRows(t, w, []convDBFixtureRow{
			{
				idx: 0,
				spec: pbGenMetaSpec{
					stepIndices:   []int{3},
					inputTokens:   2000,
					outputTokens:  300,
					cacheRead:     500,
					d11Sec:        1,
					d12Sec:        1,
					responseModel: "gemini-3.8-flash-n",
					displayName:   "Gemini 3.8 Flash (Medium)",
					metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M319"},
				},
				stepTS: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC),
			},
		})
		walInfo, err := os.Stat(dbPath + "-wal")
		if err != nil || walInfo.Size() == 0 {
			_ = w.Close()
			return nil, "", 0, os.ErrNotExist
		}
		return w, dbPath, walInfo.Size(), nil
	}

	convDir := t.TempDir()
	writer, _, walSize, err := setupWAL(convDir)
	if err != nil && runtime.GOOS != "windows" {
		// If GOTMPDIR resides on a network share (e.g. SMB) where SQLite WAL
		// shared-memory locking is unsupported, use a tiny local /tmp dir.
		localDir, mkErr := os.MkdirTemp("/tmp", "agy-wal-test-*")
		if mkErr != nil {
			t.Fatalf("setupWAL on t.TempDir (%v) and /tmp fallback failed: %v", err, mkErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(localDir) })
		convDir = localDir
		writer, _, walSize, err = setupWAL(convDir)
	}
	if err != nil || walSize == 0 {
		t.Fatalf("failed to set up active WAL fixture: err=%v walSize=%d", err, walSize)
	}
	defer writer.Close()

	database, calc := newInMemoryDBAndCalc(t)
	sink, ch := newTestSink(t, database, calc, "local")
	s := &Scanner{
		sink:             sink,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil {
		t.Fatalf("Scan active WAL db: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 record from active -wal, got %d", n)
	}
	u := <-ch
	if u.UUID != "agy:active-wal-conv:3" || u.InputTokens != 2500 || u.CachedTokens != 500 || u.DurationMS != 2000 {
		t.Errorf("unexpected WAL usage: %+v", u)
	}
}

func TestScanConvDBSignatureCacheSkipsUnchangedAndRescansOnChangeOrOffsetReset(t *testing.T) {
	convDir := t.TempDir()
	cascadeID := "cached-conv"
	dbPath := filepath.Join(convDir, cascadeID+".db")
	baseTS := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)

	createConvDBFixture(t, dbPath, []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{1},
				inputTokens:   1000,
				outputTokens:  100,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
			},
			stepTS: baseTS,
		},
	}, "")
	// Pin a whole-second mtime so network filesystems (e.g. SMB) do not shift
	// sub-second mtime metadata between tick 1 and tick 2.
	_ = os.Chtimes(dbPath, baseTS, baseTS)

	database, calc := newInMemoryDBAndCalc(t)
	sink, _ := newTestSink(t, database, calc, "local")

	var openCalls atomic.Int32
	s := &Scanner{
		sink:             sink,
		ConversationsDir: convDir,
		convDBOpenHook: func(path string) {
			openCalls.Add(1)
		},
	}

	// Tick 1: opens DB and scans 1 record.
	n, err := s.Scan()
	if err != nil || n != 1 || openCalls.Load() != 1 {
		t.Fatalf("tick 1: err=%v n=%d opens=%d, want nil/1/1", err, n, openCalls.Load())
	}

	// Tick 2: unchanged (mtime, size) -> 0 SQLite opens!
	n, err = s.Scan()
	if err != nil || n != 0 || openCalls.Load() != 1 {
		t.Fatalf("tick 2: unchanged DB must not be opened (err=%v n=%d opens=%d)", err, n, openCalls.Load())
	}

	// Append a second row to the DB (and bump mtime slightly so signature definitely changes on fast filesystems).
	conn, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	insertConvDBRows(t, conn, []convDBFixtureRow{
		{
			idx: 1,
			spec: pbGenMetaSpec{
				stepIndices:   []int{4},
				inputTokens:   2000,
				outputTokens:  200,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
			},
			stepTS: baseTS.Add(time.Minute),
		},
	})
	conn.Close()
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dbPath, future, future)

	// Tick 3: opens DB and incrementally scans ONLY row 1.
	n, err = s.Scan()
	if err != nil || n != 1 || openCalls.Load() != 2 {
		t.Fatalf("tick 3: err=%v n=%d opens=%d, want nil/1/2", err, n, openCalls.Load())
	}

	// Reset persisted offset to 0 without changing the file -> cache must NOT skip!
	if err := database.SetOffset(convDBOffsetPrefix+cascadeID, 0); err != nil {
		t.Fatal(err)
	}
	n, err = s.Scan()
	if err != nil || n != 2 || openCalls.Load() != 3 {
		t.Fatalf("tick 4 after offset reset: err=%v n=%d opens=%d, want nil/2/3", err, n, openCalls.Load())
	}
}

func TestScanConvDBUpsertsTranscriptRowsWithoutDoubleCounting(t *testing.T) {
	dir := t.TempDir()
	brainDir := filepath.Join(dir, "brain")
	convDir := filepath.Join(dir, "conversations")
	cascadeID := "overlap-conv-001"

	// 1. Seed a transcript.jsonl and scan it first (no .db yet).
	logDir := filepath.Join(brainDir, cascadeID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	transcriptContent := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-07T02:00:00Z","input_tokens":1000,"cache_read_tokens":500,"output_tokens":100}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","created_at":"2026-12-07T02:01:00Z","input_tokens":2000,"cache_read_tokens":1000,"output_tokens":200}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(transcriptContent), 0644); err != nil {
		t.Fatal(err)
	}

	database, calc := newInMemoryDBAndCalc(t)
	sink, _ := newTestSink(t, database, calc, "dev-local")
	s := &Scanner{
		sink:             sink,
		BrainDir:         brainDir,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil || n != 2 {
		t.Fatalf("transcript scan: err=%v n=%d, want nil/2", err, n)
	}

	// 2. Now create the corresponding .db with exact model + duration_ms for the same step indices [1, 4].
	dbPath := filepath.Join(convDir, cascadeID+".db")
	createConvDBFixture(t, dbPath, []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{1, 2},
				inputTokens:   1000,
				cacheRead:     500,
				outputTokens:  100,
				d11Sec:        2,
				d12Sec:        1,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M535"},
			},
			stepTS: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC),
		},
		{
			idx: 1,
			spec: pbGenMetaSpec{
				stepIndices:   []int{4, 5},
				inputTokens:   2000,
				cacheRead:     1000,
				outputTokens:  200,
				d11Sec:        3,
				d12Sec:        2,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
				metadataMap:   map[string]string{"model_enum": "MODEL_PLACEHOLDER_M535"},
			},
			stepTS: time.Date(2026, 12, 7, 2, 1, 0, 0, time.UTC),
		},
	}, "file:///Users/c/token")

	n, err = s.Scan()
	if err != nil || n != 2 {
		t.Fatalf("convdb scan: err=%v n=%d, want nil/2", err, n)
	}

	// Verify DB has STILL only 2 active rows (UPSERTed cleanly, zero double-counting) with updated model & duration!
	stats, err := database.QueryStatsSince(time.Time{}, "dev-local", antigravity.Source)
	if err != nil {
		t.Fatalf("QueryStatsSince: %v", err)
	}
	if len(stats) != 1 || stats[0].Model != "gemini-4-neon" || stats[0].Events != 2 {
		t.Fatalf("expected 1 model gemini-4-neon with 2 events (zero double-counting), got %+v", stats)
	}
	if stats[0].DurationMS != 8000 || stats[0].TimedOutputTokens != 300 {
		t.Errorf("expected duration=8000 timedOutput=300, got dur=%d timed=%d", stats[0].DurationMS, stats[0].TimedOutputTokens)
	}
}

func TestScanConvDBSupersedesLegacyRPCRowsLocalOnly(t *testing.T) {
	convDir := t.TempDir()
	cascadeID := "legacy-rpc-conv"
	ts := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

	database, calc := newInMemoryDBAndCalc(t)

	// Pre-seed legacy RPC rows using gmIdx (0, 1, 2) on BOTH local and remote devices.
	for _, devID := range []string{"dev-local", "dev-remote"} {
		for gmIdx := 0; gmIdx < 3; gmIdx++ {
			u := model.TokenUsage{
				Source:       antigravity.Source,
				Model:        "gemini-3.8-flash",
				Project:      "token",
				InputTokens:  1000,
				OutputTokens: 100,
				Timestamp:    ts.Add(time.Duration(gmIdx) * time.Minute),
				UUID:         "agy:" + cascadeID + ":" + string(rune('0'+gmIdx)),
			}
			if err := database.InsertUsageWithTime(u, 0.01, u.Timestamp, "agy://"+cascadeID, devID); err != nil {
				t.Fatalf("seed legacy row (%s, %d): %v", devID, gmIdx, err)
			}
		}
	}

	// Create conversation DB whose real step_indices[0] are 2 (collides with gmIdx=2) and 5 (disjoint from 0, 1).
	dbPath := filepath.Join(convDir, cascadeID+".db")
	createConvDBFixture(t, dbPath, []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{2},
				inputTokens:   1000,
				outputTokens:  100,
				responseModel: "gemini-3.8-flash-n",
				displayName:   "Gemini 3.8 Flash (Medium)",
			},
			stepTS: ts,
		},
		{
			idx: 1,
			spec: pbGenMetaSpec{
				stepIndices:   []int{5},
				inputTokens:   2000,
				outputTokens:  200,
				responseModel: "gemini-3.8-flash-n",
				displayName:   "Gemini 3.8 Flash (Medium)",
			},
			stepTS: ts.Add(time.Minute),
		},
	}, "file:///Users/c/token")

	sink, _ := newTestSink(t, database, calc, "dev-local")
	s := &Scanner{
		sink:             sink,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil || n != 2 {
		t.Fatalf("Scan: err=%v n=%d, want nil/2", err, n)
	}

	// Local device: legacy agy:// rows superseded, only the 2 convdb rows active (in=3000, out=300)!
	localStats, err := database.QueryStatsSince(time.Time{}, "dev-local", antigravity.Source)
	if err != nil {
		t.Fatal(err)
	}
	if len(localStats) != 1 || localStats[0].Events != 2 || localStats[0].InputTokens != 3000 || localStats[0].OutputTokens != 300 {
		t.Fatalf("local stats should have exactly 2 active convdb rows (3000 in, 300 out), got %+v", localStats)
	}

	// Remote device: completely untouched (still 3 active rows)!
	remoteStats, err := database.QueryStatsSince(time.Time{}, "dev-remote", antigravity.Source)
	if err != nil {
		t.Fatal(err)
	}
	if len(remoteStats) != 1 || remoteStats[0].Events != 3 {
		t.Fatalf("remote device rows must remain untouched (3 events), got %+v", remoteStats)
	}
}

func TestScanFallsBackToTranscriptOnlyWhenNoDB(t *testing.T) {
	dir := t.TempDir()
	brainDir := filepath.Join(dir, "brain")
	convDir := filepath.Join(dir, "conversations")

	writeTranscript := func(cid string, stepIdx int, inTok int) {
		logDir := filepath.Join(brainDir, cid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0755); err != nil {
			t.Fatal(err)
		}
		line := `{"step_index":` + jsonInt(stepIdx) + `,"type":"PLANNER_RESPONSE","created_at":"2026-12-07T05:00:00Z","input_tokens":` + jsonInt(inTok) + `,"cache_read_tokens":0,"output_tokens":50}` + "\n"
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(line), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// conv-both has BOTH .db (model gemini-4-neon) and transcript (which would guess gemini-3.8-flash).
	writeTranscript("conv-both", 1, 9999)
	createConvDBFixture(t, filepath.Join(convDir, "conv-both.db"), []convDBFixtureRow{
		{
			idx: 0,
			spec: pbGenMetaSpec{
				stepIndices:   []int{1},
				inputTokens:   1234,
				outputTokens:  50,
				responseModel: "gemini-4-neon",
				displayName:   "Gemini 4 Neon (XHigh)",
			},
			stepTS: time.Date(2026, 12, 7, 5, 0, 0, 0, time.UTC),
		},
	}, "")

	// conv-transcript-only has ONLY transcript.jsonl (no .db).
	writeTranscript("conv-transcript-only", 2, 777)

	database, calc := newInMemoryDBAndCalc(t)
	sink, ch := newTestSink(t, database, calc, "local")
	s := &Scanner{
		sink:             sink,
		BrainDir:         brainDir,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 records (1 from db, 1 from transcript fallback), got %d", n)
	}

	got := make(map[string]model.TokenUsage)
	for len(ch) > 0 {
		u := <-ch
		got[u.UUID] = u
	}
	if u, ok := got["agy:conv-both:1"]; !ok || u.Model != "gemini-4-neon" || u.InputTokens != 1234 {
		t.Errorf("conv-both must come ONLY from .db, got %+v", u)
	}
	if u, ok := got["agy:conv-transcript-only:2"]; !ok || u.InputTokens != 777 {
		t.Errorf("conv-transcript-only must fall back to transcript.jsonl, got %+v", u)
	}
}

func jsonInt(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestScanDoesNotPollRPCPorts(t *testing.T) {
	var rpcHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	port := portFromURL(t, srv.URL)
	logDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(logDir, "cli-20261207_000000.log"), []byte(logPortLine(os.Getpid(), port)), 0644); err != nil {
		t.Fatal(err)
	}

	database, calc := newInMemoryDBAndCalc(t)
	sink, _ := newTestSink(t, database, calc, "local")
	s := &Scanner{
		sink:             sink,
		LogDir:           logDir,
		ConversationsDir: t.TempDir(),
	}

	if _, err := s.Scan(); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if rpcHits.Load() != 0 {
		t.Fatalf("Scanner.Scan() must NOT poll localhost RPC ports, got %d requests", rpcHits.Load())
	}
}

func TestScanConvDBPreloadsOffsetsAndBatchesRunInTx(t *testing.T) {
	convDir := t.TempDir()
	cascadeID := "tx-convdb-001"
	ts := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)

	createConvDBFixture(t, filepath.Join(convDir, cascadeID+".db"), []convDBFixtureRow{
		{idx: 0, spec: pbGenMetaSpec{stepIndices: []int{1}, inputTokens: 1000, outputTokens: 100, displayName: "Gemini 4 Neon (XHigh)", responseModel: "gemini-4-neon"}, stepTS: ts},
		{idx: 1, spec: pbGenMetaSpec{stepIndices: []int{3}, inputTokens: 2000, outputTokens: 200, displayName: "Gemini 4 Neon (XHigh)", responseModel: "gemini-4-neon"}, stepTS: ts.Add(time.Minute)},
		{idx: 2, spec: pbGenMetaSpec{stepIndices: []int{6}, inputTokens: 3000, outputTokens: 300, displayName: "Gemini 4 Neon (XHigh)", responseModel: "gemini-4-neon"}, stepTS: ts.Add(2 * time.Minute)},
	}, "")

	database, calc := newInMemoryDBAndCalc(t)
	dbSink := source.NewDBSink(database, calc, "test-device", nil)
	spy := &spyTxSink{inner: dbSink}

	s := &Scanner{
		sink:             spy,
		ConversationsDir: convDir,
	}

	n, err := s.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if n != 3 {
		t.Fatalf("want 3 records, got %d", n)
	}
	if spy.allOffsetsCalls != 1 {
		t.Errorf("expected AllOffsets called once, got %d", spy.allOffsetsCalls)
	}
	if spy.offsetCalls != 0 {
		t.Errorf("expected 0 per-key Offset calls, got %d", spy.offsetCalls)
	}
	if spy.runInTxCalls != 1 || spy.directEmitCalls != 0 || spy.txEmitCalls != 3 {
		t.Errorf("expected 1 RunInTx with 3 tx emits and 0 direct emits, got tx=%d direct=%d txEmits=%d",
			spy.runInTxCalls, spy.directEmitCalls, spy.txEmitCalls)
	}
}

func TestBackfillScansConvDBsDirectlyWithoutAgyBinary(t *testing.T) {
	// Ensure `agy` binary is not discoverable via PATH.
	t.Setenv("PATH", "")

	dir := t.TempDir()
	convDir := filepath.Join(dir, "conversations")
	brainDir := filepath.Join(dir, "brain")
	ts := time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC)

	createConvDBFixture(t, filepath.Join(convDir, "conv-a.db"), []convDBFixtureRow{
		{idx: 0, spec: pbGenMetaSpec{stepIndices: []int{1}, inputTokens: 1000, outputTokens: 100, displayName: "Gemini 4 Neon (XHigh)", responseModel: "gemini-4-neon"}, stepTS: ts},
	}, "file:///Users/c/proj-a")
	createConvDBFixture(t, filepath.Join(convDir, "conv-b.db"), []convDBFixtureRow{
		{idx: 0, spec: pbGenMetaSpec{stepIndices: []int{2}, inputTokens: 2000, outputTokens: 200, displayName: "Claude Opus 5.5 (High)", responseModel: "claude-opus-5-5-high"}, stepTS: ts},
	}, "file:///Users/c/proj-b")

	// Also add a transcript-only conversation to verify Backfill covers fallback transcripts too.
	logDir := filepath.Join(brainDir, "conv-c", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-07T07:05:00Z","input_tokens":500,"cache_read_tokens":0,"output_tokens":50}`+"\n",
	), 0644); err != nil {
		t.Fatal(err)
	}

	database, calc := newInMemoryDBAndCalc(t)
	sink, _ := newTestSink(t, database, calc, "local")
	s := &Scanner{
		sink:             sink,
		ConversationsDir: convDir,
		BrainDir:         brainDir,
	}

	n, err := s.Backfill()
	if err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if n != 3 {
		t.Fatalf("Backfill want 3 records, got %d", n)
	}

	// Second Backfill must be idempotent (0 new records).
	n2, err := s.Backfill()
	if err != nil {
		t.Fatalf("second Backfill: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("second Backfill want 0 new records, got %d", n2)
	}
}
