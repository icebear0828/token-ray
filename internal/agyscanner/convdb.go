package agyscanner

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"ai-flight-dashboard/internal/antigravity"
	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/watcher"
)

const (
	convDBOffsetPrefix   = "agy:convdb:"
	convDBFilePathPrefix = "agy-db://"
	legacyRPCPathPrefix  = "agy://"
)

// ConvDBUsage holds one Antigravity generation event decoded from a
// conversation SQLite DB, keeping both the canonical TokenUsage and the
// unmodified raw model variant metadata.
type ConvDBUsage struct {
	Usage     model.TokenUsage
	RawModel  string
	ModelEnum string
}

// buildTokenUsage converts a parsed ConvDBUsage into the model.TokenUsage
// emitted to the sink, preserving raw model variant metadata.
func buildTokenUsage(rec ConvDBUsage) model.TokenUsage {
	u := rec.Usage
	u.RawModel = rec.RawModel
	u.ModelEnum = rec.ModelEnum
	return u
}

type convDBSignature struct {
	dbModUnixNano  int64
	dbSize         int64
	walExists      bool
	walModUnixNano int64
	walSize        int64
}

type convDBCacheEntry struct {
	sig        convDBSignature
	lastOffset int64
}

// sqliteReadOnlyURI builds a safe read-only SQLite URI for opening an
// Antigravity conversation DB without creating sidecar files or blocking CLI
// writes:
//   - When no non-empty -wal exists: mode=ro&immutable=1 (never touches disk).
//   - When a non-empty -wal exists: mode=ro&_busy_timeout=1000 (reads live WAL).
func sqliteReadOnlyURI(path string, hasWAL bool) string {
	slashed := filepath.ToSlash(path)
	escaped := strings.NewReplacer(
		"%", "%25",
		"?", "%3F",
		"#", "%23",
	).Replace(slashed)

	prefix := "file:"
	if !strings.HasPrefix(escaped, "/") {
		prefix = "file:/"
	}
	if hasWAL {
		return prefix + escaped + "?mode=ro&_busy_timeout=1000"
	}
	return prefix + escaped + "?mode=ro&immutable=1"
}

func hasNonEmptyWAL(dbPath string) bool {
	info, err := os.Stat(dbPath + "-wal")
	return err == nil && info.Size() > 0
}

// ScanConvDBs scans all ~/.gemini/antigravity-cli/conversations/*.db files
// directly via read-only SQLite and emits new generation records.
func (s *Scanner) ScanConvDBs() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	offsets, hasOffsets := s.allOffsets()
	_, n, err := s.scanConvDBsWithOffsets(offsets, hasOffsets)
	s.syncOffsetVersion()
	return n, err
}

func (s *Scanner) scanConvDBsWithOffsets(offsets map[string]int64, _ bool) (map[string]struct{}, int, error) {
	if s.ConversationsDir == "" {
		return nil, 0, nil
	}

	dirInfo, err := os.Stat(s.ConversationsDir)
	if err != nil {
		if os.IsNotExist(err) {
			s.convDirLoaded = false
			s.convHot = nil
			s.convAllIDs = nil
			return nil, 0, nil
		}
		return nil, 0, err
	}

	type dbCandidate struct {
		cascadeID string
		name      string
		path      string
		dbInfo    os.FileInfo
		walSig    fileSignature
		hasWAL    bool
	}

	now := time.Now()
	hotWindow := s.effectiveHotWindow()
	convFullInterval := s.effectiveConvFullInterval()

	needFullReadDir := !s.convDirLoaded ||
		!dirInfo.ModTime().Equal(s.convDirMtime) ||
		s.lastConvFull.IsZero() ||
		now.Sub(s.lastConvFull) >= convFullInterval

	var candidates []dbCandidate
	var presentIDs map[string]struct{}

	if needFullReadDir {
		if s.convReadDirHook != nil {
			s.convReadDirHook()
		}
		entries, err := os.ReadDir(s.ConversationsDir)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, 0, nil
			}
			return nil, 0, err
		}

		walSigs := make(map[string]fileSignature)
		presentIDs = make(map[string]struct{}, len(entries))
		presentPaths := make(map[string]struct{}, len(entries))
		nextHot := make(map[string]struct{})

		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasSuffix(name, ".db-wal") {
				if info, err := e.Info(); err == nil {
					walSigs[name] = fileSignature{modTime: info.ModTime(), size: info.Size()}
				}
				continue
			}
			if !strings.HasSuffix(name, ".db") {
				continue
			}
			cascadeID := strings.TrimSuffix(name, ".db")
			if cascadeID == "" {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			dbPath := filepath.Join(s.ConversationsDir, name)
			presentIDs[cascadeID] = struct{}{}
			presentPaths[dbPath] = struct{}{}
			candidates = append(candidates, dbCandidate{
				cascadeID: cascadeID,
				name:      name,
				path:      dbPath,
				dbInfo:    info,
			})
		}

		for i := range candidates {
			if ws, ok := walSigs[candidates[i].name+"-wal"]; ok {
				candidates[i].walSig = ws
				candidates[i].hasWAL = true
			}
			if candidates[i].hasWAL || now.Sub(candidates[i].dbInfo.ModTime()) <= hotWindow {
				nextHot[candidates[i].cascadeID] = struct{}{}
			}
		}

		// Prune deleted DBs from the in-memory signature cache.
		for path := range s.convDBCache {
			if _, ok := presentPaths[path]; !ok {
				delete(s.convDBCache, path)
			}
		}

		s.convDirMtime = dirInfo.ModTime()
		s.convDirLoaded = true
		s.lastConvFull = now
		s.convAllIDs = presentIDs
		s.convHot = nextHot
	} else {
		// Fast path: directory mtime unchanged and within ConvFullInterval.
		// Skip os.ReadDir entirely and stat only the active hot set (zero open FDs).
		if s.convHot == nil {
			s.convHot = make(map[string]struct{})
		}
		if s.convAllIDs == nil {
			s.convAllIDs = make(map[string]struct{})
		}
		presentIDs = s.convAllIDs

		candidates = make([]dbCandidate, 0, len(s.convHot))
		for cid := range s.convHot {
			name := cid + ".db"
			dbPath := filepath.Join(s.ConversationsDir, name)
			info, statErr := os.Stat(dbPath)
			if statErr != nil {
				if os.IsNotExist(statErr) {
					delete(s.convHot, cid)
					delete(s.convAllIDs, cid)
					delete(s.convDBCache, dbPath)
				}
				continue
			}
			s.convAllIDs[cid] = struct{}{}
			cand := dbCandidate{
				cascadeID: cid,
				name:      name,
				path:      dbPath,
				dbInfo:    info,
			}
			if walInfo, walErr := os.Stat(dbPath + "-wal"); walErr == nil {
				cand.hasWAL = true
				cand.walSig = fileSignature{modTime: walInfo.ModTime(), size: walInfo.Size()}
			}
			candidates = append(candidates, cand)
		}
	}

	if len(candidates) == 0 {
		return presentIDs, 0, nil
	}

	var workspaces map[string]string
	workspacesLoaded := false
	total := 0

	for _, cand := range candidates {
		sig := convDBSignature{
			dbModUnixNano: cand.dbInfo.ModTime().UnixNano(),
			dbSize:        cand.dbInfo.Size(),
		}
		if cand.hasWAL {
			sig.walExists = true
			sig.walModUnixNano = cand.walSig.modTime.UnixNano()
			sig.walSize = cand.walSig.size
		}

		offsetKey := convDBOffsetPrefix + cand.cascadeID
		lastOffset, err := s.offsetFor(offsets, offsetKey)
		if err != nil {
			continue
		}

		if cached, ok := s.convDBCache[cand.path]; ok && cached.sig == sig && lastOffset >= cached.lastOffset {
			if !needFullReadDir && !sig.walExists && now.Sub(cand.dbInfo.ModTime()) > hotWindow {
				delete(s.convHot, cand.cascadeID)
			}
			continue
		}

		if !workspacesLoaded {
			workspaces = s.loadWorkspaces()
			workspacesLoaded = true
		}

		if s.convDBOpenHook != nil {
			s.convDBOpenHook(cand.path)
		}

		recs, nextIdx, err := parseConvDB(cand.path, cand.cascadeID, lastOffset, workspaces)
		if err != nil {
			continue
		}

		if len(recs) > 0 || nextIdx > lastOffset {
			usages := make([]model.TokenUsage, len(recs))
			for i, rec := range recs {
				usages[i] = buildTokenUsage(rec)
			}
			supersedeLegacy := lastOffset == 0 && len(usages) > 0
			n, err := s.emitConvDBAndSetOffset(usages, cand.cascadeID, offsetKey, nextIdx, supersedeLegacy)
			if err != nil {
				continue
			}
			if offsets != nil {
				offsets[offsetKey] = nextIdx
			}
			total += n
		}

		if s.convDBCache == nil {
			s.convDBCache = make(map[string]convDBCacheEntry)
		}
		s.convDBCache[cand.path] = convDBCacheEntry{
			sig:        sig,
			lastOffset: nextIdx,
		}
	}

	return presentIDs, total, nil
}

func (s *Scanner) emitConvDBAndSetOffset(usages []model.TokenUsage, cascadeID, offsetKey string, newOffset int64, supersedeLegacy bool) (int, error) {
	filePath := convDBFilePathPrefix + cascadeID
	write := func(sink source.Sink) (int, error) {
		if supersedeLegacy && sink.DeviceID() != "" {
			if _, err := sink.Supersede(antigravity.Source, legacyRPCPathPrefix+cascadeID, sink.DeviceID(), "agy:"+cascadeID+":"); err != nil {
				return 0, err
			}
		}
		count := 0
		for _, u := range usages {
			if err := sink.Emit(u, filePath); err != nil {
				return count, err
			}
			count++
		}
		if err := sink.SetOffset(offsetKey, newOffset); err != nil {
			return count, err
		}
		return count, nil
	}

	if runner, ok := s.sink.(source.TxRunner); ok {
		var count int
		err := runner.RunInTx(func(txSink source.Sink) error {
			var err error
			count, err = write(txSink)
			return err
		})
		if err != nil {
			return 0, err
		}
		return count, nil
	}

	return write(s.sink)
}

func (s *Scanner) listConvDBIDs() map[string]struct{} {
	if s.ConversationsDir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.ConversationsDir)
	if err != nil {
		return nil
	}
	ids := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".db") {
			if cid := strings.TrimSuffix(name, ".db"); cid != "" {
				ids[cid] = struct{}{}
			}
		}
	}
	return ids
}

type rawGenMetaRow struct {
	idx int64
	gm  decodedGenMetadata
}

// parseConvDB opens an Antigravity conversation SQLite DB read-only and parses
// all gen_metadata rows with idx >= fromIdx. It returns the parsed ConvDBUsage
// records and the next offset (maxIdx + 1, or fromIdx if no new rows exist).
func parseConvDB(dbPath, cascadeID string, fromIdx int64, workspaces map[string]string) ([]ConvDBUsage, int64, error) {
	uri := sqliteReadOnlyURI(dbPath, hasNonEmptyWAL(dbPath))
	conn, err := sql.Open("sqlite3", uri)
	if err != nil {
		return nil, fromIdx, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)

	rows, err := conn.Query(`SELECT idx, data FROM gen_metadata WHERE idx >= ? ORDER BY idx ASC`, fromIdx)
	if err != nil {
		return nil, fromIdx, err
	}

	var decoded []rawGenMetaRow
	var maxIdx int64 = -1
	for rows.Next() {
		var idx int64
		var blob []byte
		if err := rows.Scan(&idx, &blob); err != nil {
			rows.Close()
			return nil, fromIdx, err
		}
		if idx > maxIdx {
			maxIdx = idx
		}
		if len(blob) == 0 {
			continue
		}
		gm, err := decodeGenMetadata(blob)
		if err != nil {
			continue
		}
		if gm.InputTokens == 0 && gm.OutputTokens == 0 {
			continue
		}
		decoded = append(decoded, rawGenMetaRow{idx: idx, gm: gm})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fromIdx, err
	}
	rows.Close()

	if maxIdx < 0 {
		return nil, fromIdx, nil
	}
	nextIdx := maxIdx + 1
	if len(decoded) == 0 {
		return nil, nextIdx, nil
	}

	// Collect unique step_indices[0] values to fetch exact created_at timestamps.
	stepIDSet := make(map[int]struct{}, len(decoded))
	for _, r := range decoded {
		if len(r.gm.StepIndices) > 0 {
			stepIDSet[r.gm.StepIndices[0]] = struct{}{}
		}
	}
	stepTimestamps := loadStepTimestamps(conn, stepIDSet)

	// Resolve project workspace: history.jsonl[cascadeID] -> history.jsonl[root_cascade_id]
	// -> trajectory_metadata_blob workspace URI.
	wsPath := workspaces[cascadeID]
	if wsPath == "" {
		for _, r := range decoded {
			if r.gm.RootCascadeID != "" {
				if rootWS := workspaces[r.gm.RootCascadeID]; rootWS != "" {
					wsPath = rootWS
					break
				}
			}
		}
	}
	if wsPath == "" {
		wsPath = loadTrajectoryBlobWorkspace(conn)
	}
	project := watcher.ExtractProjectNameFromCWD(wsPath)

	fallbackTS := time.Now().UTC()
	if info, err := os.Stat(dbPath); err == nil && !info.ModTime().IsZero() {
		fallbackTS = info.ModTime().UTC()
	}

	result := make([]ConvDBUsage, 0, len(decoded))
	for _, r := range decoded {
		gm := r.gm
		totalInput := gm.InputTokens + gm.CacheReadTokens

		modelName := normalizeDisplayName(gm.ModelDisplayName)
		if modelName == "" {
			modelName = normalizeResponseModel(gm.ResponseModel)
		}
		if modelName == "" {
			modelName = "unknown"
		}

		uuidIdx := r.idx
		ts := fallbackTS
		if len(gm.StepIndices) > 0 {
			stepIdx := gm.StepIndices[0]
			uuidIdx = int64(stepIdx)
			if stepTS, ok := stepTimestamps[stepIdx]; ok {
				ts = stepTS
			}
		}

		u := model.TokenUsage{
			Source:       antigravity.Source,
			Model:        modelName,
			Project:      project,
			InputTokens:  totalInput,
			CachedTokens: gm.CacheReadTokens,
			OutputTokens: gm.OutputTokens,
			Timestamp:    ts,
			UUID:         fmt.Sprintf("agy:%s:%d", cascadeID, uuidIdx),
		}
		if gm.DurationMS > 0 && gm.OutputTokens > 0 {
			u.DurationMS = gm.DurationMS
			u.TimedOutputTokens = gm.OutputTokens
		}

		result = append(result, ConvDBUsage{
			Usage:     u,
			RawModel:  gm.ResponseModel,
			ModelEnum: gm.ModelEnum,
		})
	}

	return result, nextIdx, nil
}

func loadStepTimestamps(conn *sql.DB, stepIDSet map[int]struct{}) map[int]time.Time {
	if len(stepIDSet) == 0 {
		return nil
	}
	ids := make([]int, 0, len(stepIDSet))
	for id := range stepIDSet {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	timestamps := make(map[int]time.Time, len(ids))
	const chunkSize = 500
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		query := "SELECT idx, metadata FROM steps WHERE idx IN (" + strings.Join(placeholders, ",") + ") AND metadata IS NOT NULL"
		rows, err := conn.Query(query, args...)
		if err != nil {
			return timestamps
		}
		for rows.Next() {
			var idx int
			var meta []byte
			if err := rows.Scan(&idx, &meta); err != nil {
				continue
			}
			if ts, ok := decodeStepTimestamp(meta); ok {
				timestamps[idx] = ts
			}
		}
		rows.Close()
	}
	return timestamps
}

func loadTrajectoryBlobWorkspace(conn *sql.DB) string {
	var blob []byte
	err := conn.QueryRow(`SELECT data FROM trajectory_metadata_blob WHERE id = 'main' LIMIT 1`).Scan(&blob)
	if err != nil || len(blob) == 0 {
		return ""
	}
	return decodeTrajectoryWorkspace(blob)
}
