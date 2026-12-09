package codexusage

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/testutil"
)

type spySupersedeSink struct {
	inner          *source.DBSink
	supersedeCalls atomic.Int32
}

func (s *spySupersedeSink) DeviceID() string                     { return s.inner.DeviceID() }
func (s *spySupersedeSink) Emit(u model.TokenUsage, p string) error { return s.inner.Emit(u, p) }
func (s *spySupersedeSink) Offset(k string) (int64, error)       { return s.inner.Offset(k) }
func (s *spySupersedeSink) SetOffset(k string, v int64) error    { return s.inner.SetOffset(k, v) }
func (s *spySupersedeSink) AllOffsets() (map[string]int64, error) { return s.inner.AllOffsets() }
func (s *spySupersedeSink) OffsetVersion() uint64                { return s.inner.OffsetVersion() }
func (s *spySupersedeSink) RunInTx(fn func(source.Sink) error) error {
	return s.inner.RunInTx(fn)
}
func (s *spySupersedeSink) Supersede(src, fp, dev, prefix string) (int64, error) {
	s.supersedeCalls.Add(1)
	return s.inner.Supersede(src, fp, dev, prefix)
}

func TestCodexSkipsColdSessionsAndRedundantSupersede(t *testing.T) {
	database := testutil.NewTestDB(t)
	calc := testutil.NewTestCalc(t)
	spy := &spySupersedeSink{inner: source.NewDBSink(database, calc, "local", nil)}

	dir := t.TempDir()
	sessionsDir := filepath.Join(dir, "sessions", "2026", "05", "07")
	if err := os.MkdirAll(sessionsDir, 0755); err != nil {
		t.Fatal(err)
	}

	line := `{"timestamp":"2026-05-07T11:13:00.000Z","type":"session_meta","payload":{"id":"cold-1","cwd":"/work/p"}}` + "\n" +
		`{"timestamp":"2026-05-07T11:13:02.000Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":100,"output_tokens":50}}}}` + "\n"
	coldPath := filepath.Join(sessionsDir, "rollout-cold-1.jsonl")
	if err := os.WriteFile(coldPath, []byte(line), 0644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(coldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	var statCount atomic.Int32
	s := NewWithSessionPaths(spy, "", filepath.Join(dir, "logs_2.sqlite"), filepath.Join(dir, "sessions"))
	s.fullInterval = time.Hour
	s.hotWindow = 24 * time.Hour
	s.sessionStatHook = func(string) { statCount.Add(1) }

	// Tick 1: initial full walk imports the cold session and runs Supersede once.
	if n, err := s.Scan(); err != nil || n != 1 {
		t.Fatalf("tick 1: n=%d err=%v", n, err)
	}
	if got := spy.supersedeCalls.Load(); got != 1 {
		t.Fatalf("tick 1: want 1 Supersede call, got %d", got)
	}

	// Tick 2 & 3: idle fast ticks must stat 0 cold sessions and call Supersede 0 times.
	statCount.Store(0)
	if n, err := s.Scan(); err != nil || n != 0 {
		t.Fatalf("tick 2: n=%d err=%v", n, err)
	}
	if n, err := s.Scan(); err != nil || n != 0 {
		t.Fatalf("tick 3: n=%d err=%v", n, err)
	}
	if got := statCount.Load(); got != 0 {
		t.Fatalf("idle ticks must stat 0 cold sessions, got %d", got)
	}
	if got := spy.supersedeCalls.Load(); got != 1 {
		t.Fatalf("idle ticks must not repeat Supersede, got %d total calls", got)
	}
}
