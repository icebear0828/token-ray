package agyscanner

// Backfill scans all Antigravity conversation SQLite DBs directly on disk,
// then falls back to transcript.jsonl for any conversations without a .db file.
// Returns the total number of new records inserted.
func (s *Scanner) Backfill() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Reset in-memory signature cache so Backfill always inspects files freshly
	// while still respecting persisted agy:convdb:* offsets.
	s.convDBCache = nil
	s.convDirLoaded = false
	s.hasOffsetsVer = false
	s.offsetsCache = nil

	offsets, hasOffsets := s.allOffsets()
	total := 0

	convDBIDs, n, err := s.scanConvDBsWithOffsets(offsets, hasOffsets)
	if err != nil {
		return total, err
	}
	total += n

	if tn, err := s.scanTranscriptsWithOffsets(offsets, hasOffsets, convDBIDs, true); err == nil {
		total += tn
	}
	return total, nil
}
