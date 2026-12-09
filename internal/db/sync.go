package db

import (
	"ai-flight-dashboard/internal/model"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// UpsertSyncRecord applies a LAN synchronization record, including tombstone-like
// superseded markers for legacy rows that do not have UUIDs.
// It blocks hot-after-cold resurrection when an equal-or-newer cold rollup already
// covers the row's bucket, and subtracts archived session_watermarks for bare
// cumulative codex-session:* rows relayed from legacy v1.14 peers.
func (d *DB) UpsertSyncRecord(r model.SyncRecord) error {
	return upsertSyncRecordExec(d.conn, r)
}

// UpsertSyncRecordsBatch applies a page of LAN synchronization records inside a
// single SQLite transaction so syncing up to 1,000 rows costs one commit.
func (d *DB) UpsertSyncRecordsBatch(records []model.SyncRecord) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, r := range records {
		if err := upsertSyncRecordExec(tx, r); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func upsertSyncRecordExec(e sqlExecer, r model.SyncRecord) error {
	deviceID := r.DeviceID
	if deviceID == "" {
		deviceID = r.TokenUsage.DeviceID
	}
	u := r.TokenUsage
	u.DeviceID = deviceID
	updatedAt := r.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	if r.Superseded {
		if u.UUID != "" {
			return insertUsageWithTimeUpdatedAtExec(e, u, r.CostUSD, u.Timestamp, r.FilePath, deviceID, updatedAt, true, false)
		}
		return supersedeOrInsertLegacySyncRecordExec(e, u, r.CostUSD, r.FilePath, deviceID, updatedAt)
	}
	if !u.Timestamp.IsZero() {
		covered, err := hasCoveringColdRollupExec(e, deviceID, u.Source, u.Model, u.Project, formatHourBucket(u.Timestamp), updatedAt)
		if err != nil {
			return err
		}
		if covered {
			return nil
		}
	}
	// Bare codex-session:<id> rows (without #epoch:N) come from legacy v1.14 peers
	// carrying cumulative session totals; apply session_watermarks so resuming an
	// archived session never double-counts. Modern v1.15 peers emit #epoch:N deltas
	// that must be inserted as-is.
	applyWatermark := isCumulativeSessionUUID(u.UUID) && !strings.Contains(u.UUID, sessionEpochMarker)
	return insertUsageWithTimeUpdatedAtExec(e, u, r.CostUSD, u.Timestamp, r.FilePath, deviceID, updatedAt, false, applyWatermark)
}

func hasCoveringColdRollupExec(e sqlExecer, deviceID, source, modelName, project, hourBucket string, updatedAt time.Time) (bool, error) {
	var exists int
	err := e.QueryRow(`
		SELECT 1 FROM usage_hourly_rollups
		WHERE hour_bucket = ?
			AND device_id = ?
			AND source = ?
			AND model = ?
			AND project = ?
			AND julianday(updated_at) >= julianday(?)
		LIMIT 1
	`, hourBucket, deviceID, source, modelName, project, formatLogTimestamp(updatedAt)).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

func supersedeOrInsertLegacySyncRecordExec(e sqlExecer, u model.TokenUsage, cost float64, filePath string, deviceID string, updatedAtTS time.Time) error {
	logTimestamp := formatLogTimestamp(u.Timestamp)
	updatedAt := formatLogTimestamp(updatedAtTS)
	result, err := e.Exec(`UPDATE usage_records SET superseded = 1, updated_at = ?
		WHERE log_timestamp = ? AND source = ? AND model = ? AND input_tokens = ? AND cached_tokens = ?
			AND cache_creation_tokens = ? AND output_tokens = ? AND file_path = ?
			AND device_id = ? AND (uuid IS NULL OR uuid = '')`,
		updatedAt, logTimestamp, u.Source, u.Model, u.InputTokens, u.CachedTokens, u.CacheCreationTokens, u.OutputTokens, filePath, deviceID,
	)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil {
		return err
	} else if changed > 0 {
		return nil
	}
	return insertUsageWithTimeUpdatedAtExec(e, u, cost, u.Timestamp, filePath, deviceID, updatedAtTS, true, false)
}

// QuerySyncRecordsSince returns raw hot records for P2P LAN DB synchronization.
// The cursor is based on updated_at, not log_timestamp, so historical repairs
// and superseded markers propagate even when the underlying usage happened long ago.
func (d *DB) QuerySyncRecordsSince(since time.Time) ([]model.SyncRecord, error) {
	page, err := d.QuerySyncRecordsPage(since, 0, 0)
	if err != nil {
		return nil, err
	}
	return page.Records, nil
}

// QuerySyncRecordsPage returns a page of hot synchronization records. The cursor
// is (updated_at, id), so rows with identical updated_at values cannot be skipped.
func (d *DB) QuerySyncRecordsPage(since time.Time, afterID int64, limit int) (model.SyncPullResponse, error) {
	return d.querySyncRecordsPage(since, afterID, limit, "")
}

// QuerySyncRecordsPageForDevice returns a page of hot records scoped to one device ID.
func (d *DB) QuerySyncRecordsPageForDevice(since time.Time, afterID int64, limit int, deviceID string) (model.SyncPullResponse, error) {
	return d.querySyncRecordsPage(since, afterID, limit, deviceID)
}

func (d *DB) querySyncRecordsPage(since time.Time, afterID int64, limit int, deviceID string) (model.SyncPullResponse, error) {
	query := `SELECT uuid, log_timestamp, source, model, COALESCE(raw_model, ''), COALESCE(model_enum, ''), project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, duration_ms, timed_output_tokens, cost_usd, file_path, device_id, COALESCE(superseded, 0), COALESCE(updated_at, timestamp, log_timestamp), id
		FROM usage_records WHERE `
	args := []interface{}{formatLogTimestamp(since)}
	if afterID > 0 {
		query += `(julianday(COALESCE(updated_at, timestamp, log_timestamp)) > julianday(?)
			OR (julianday(COALESCE(updated_at, timestamp, log_timestamp)) = julianday(?) AND id > ?))`
		args = append(args, formatLogTimestamp(since), afterID)
	} else {
		query += `julianday(COALESCE(updated_at, timestamp, log_timestamp)) >= julianday(?)`
	}
	if deviceID != "" {
		query += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	query += ` ORDER BY julianday(COALESCE(updated_at, timestamp, log_timestamp)), id`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit+1)
	}

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return model.SyncPullResponse{}, err
	}
	defer rows.Close()

	var records []model.SyncRecord
	var lastUpdatedAt time.Time
	var lastID int64
	hasMore := false
	for rows.Next() {
		var r model.SyncRecord
		var rowID int64
		var logTsStr string
		var updatedAtStr string
		var uuidStr sql.NullString
		var superseded int

		if err := rows.Scan(&uuidStr, &logTsStr, &r.Source, &r.Model, &r.RawModel, &r.ModelEnum, &r.Project, &r.InputTokens, &r.CachedTokens, &r.CacheCreationTokens, &r.OutputTokens, &r.DurationMS, &r.TimedOutputTokens, &r.CostUSD, &r.FilePath, &r.DeviceID, &superseded, &updatedAtStr, &rowID); err != nil {
			return model.SyncPullResponse{}, err
		}
		if limit > 0 && len(records) >= limit {
			hasMore = true
			break
		}

		r.UUID = uuidStr.String
		if t, err := parseLogTimestamp(logTsStr); err == nil {
			r.Timestamp = t
		}
		if t, err := parseLogTimestamp(updatedAtStr); err == nil {
			r.UpdatedAt = t
		}
		r.Superseded = superseded != 0
		records = append(records, r)
		lastUpdatedAt = r.UpdatedAt
		lastID = rowID
	}
	if err := rows.Err(); err != nil {
		return model.SyncPullResponse{}, err
	}
	return model.SyncPullResponse{
		Records:       records,
		NextUpdatedAt: lastUpdatedAt,
		NextAfterID:   lastID,
		HasMore:       hasMore,
	}, nil
}

// QuerySyncRollupsPage returns a paginated slice of cold usage_hourly_rollups
// and usage_model_variants ordered by (updated_at, rowid).
func (d *DB) QuerySyncRollupsPage(since time.Time, afterID int64, variantSince time.Time, variantAfterID int64, limit int, deviceID string, skipRollups bool, skipVariants bool) (model.SyncRollupsResponse, error) {
	var resp model.SyncRollupsResponse

	if !skipRollups {
		query := `SELECT rowid, hour_bucket, device_id, source, model, project,
			events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
			timed_output_tokens, duration_ms, timed_events, cost_usd, updated_at, COALESCE(superseded, 0)
			FROM usage_hourly_rollups WHERE `
		args := []interface{}{formatLogTimestamp(since)}
		if afterID > 0 {
			query += `(julianday(updated_at) > julianday(?) OR (julianday(updated_at) = julianday(?) AND rowid > ?))`
			args = append(args, formatLogTimestamp(since), afterID)
		} else {
			query += `julianday(updated_at) >= julianday(?)`
		}
		if deviceID != "" {
			query += ` AND device_id = ?`
			args = append(args, deviceID)
		}
		query += ` ORDER BY julianday(updated_at), rowid`
		if limit > 0 {
			query += ` LIMIT ?`
			args = append(args, limit+1)
		}

		rows, err := d.readConn.Query(query, args...)
		if err != nil {
			return model.SyncRollupsResponse{}, err
		}
		for rows.Next() {
			var r model.SyncRollupRecord
			var rowID int64
			var updatedAtStr string
			var superseded int
			if err := rows.Scan(
				&rowID, &r.HourBucket, &r.DeviceID, &r.Source, &r.Model, &r.Project,
				&r.Events, &r.InputTokens, &r.CachedTokens, &r.CacheCreationTokens, &r.OutputTokens,
				&r.TimedOutputTokens, &r.DurationMS, &r.TimedEvents, &r.CostUSD, &updatedAtStr, &superseded,
			); err != nil {
				rows.Close()
				return model.SyncRollupsResponse{}, err
			}
			if limit > 0 && len(resp.Rollups) >= limit {
				resp.HasMore = true
				break
			}
			if t, err := parseLogTimestamp(updatedAtStr); err == nil {
				r.UpdatedAt = t
			}
			r.Superseded = superseded != 0
			resp.Rollups = append(resp.Rollups, r)
			resp.NextUpdatedAt = r.UpdatedAt
			resp.NextAfterID = rowID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return model.SyncRollupsResponse{}, err
		}
		if err := rows.Close(); err != nil {
			return model.SyncRollupsResponse{}, err
		}
	}

	if !skipVariants {
		query := `SELECT rowid, hour_bucket, device_id, source, model, raw_model, model_enum,
			events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
			cost_usd, last_seen, updated_at, COALESCE(superseded, 0)
			FROM usage_model_variants WHERE `
		args := []interface{}{formatLogTimestamp(variantSince)}
		if variantAfterID > 0 {
			query += `(julianday(updated_at) > julianday(?) OR (julianday(updated_at) = julianday(?) AND rowid > ?))`
			args = append(args, formatLogTimestamp(variantSince), variantAfterID)
		} else {
			query += `julianday(updated_at) >= julianday(?)`
		}
		if deviceID != "" {
			query += ` AND device_id = ?`
			args = append(args, deviceID)
		}
		query += ` ORDER BY julianday(updated_at), rowid`
		if limit > 0 {
			query += ` LIMIT ?`
			args = append(args, limit+1)
		}

		rows, err := d.readConn.Query(query, args...)
		if err != nil {
			return model.SyncRollupsResponse{}, err
		}
		for rows.Next() {
			var v model.SyncVariantRollupRecord
			var rowID int64
			var updatedAtStr string
			var superseded int
			if err := rows.Scan(
				&rowID, &v.HourBucket, &v.DeviceID, &v.Source, &v.Model, &v.RawModel, &v.ModelEnum,
				&v.Events, &v.InputTokens, &v.CachedTokens, &v.CacheCreationTokens, &v.OutputTokens,
				&v.CostUSD, &v.LastSeen, &updatedAtStr, &superseded,
			); err != nil {
				rows.Close()
				return model.SyncRollupsResponse{}, err
			}
			if limit > 0 && len(resp.Variants) >= limit {
				resp.VariantHasMore = true
				break
			}
			if t, err := parseLogTimestamp(updatedAtStr); err == nil {
				v.UpdatedAt = t
			}
			v.Superseded = superseded != 0
			resp.Variants = append(resp.Variants, v)
			resp.VariantNextUpdatedAt = v.UpdatedAt
			resp.VariantNextAfterID = rowID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return model.SyncRollupsResponse{}, err
		}
		if err := rows.Close(); err != nil {
			return model.SyncRollupsResponse{}, err
		}
	}

	return resp, nil
}

// UpsertSyncRollup idempotently applies a cold hourly rollup received via LAN sync
// (replacing the bucket when updated_at >= existing) and removes any overlapping
// hot usage_records for that exact bucket with updated_at <= r.UpdatedAt so the
// peer never double-counts rows that moved from hot to cold.
func (d *DB) UpsertSyncRollup(r model.SyncRollupRecord) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := upsertSyncRollupExec(tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertSyncRollupsBatch applies a page of cold hourly rollups and variant
// rollups inside a single SQLite transaction.
func (d *DB) UpsertSyncRollupsBatch(rollups []model.SyncRollupRecord, variants []model.SyncVariantRollupRecord) error {
	if len(rollups) == 0 && len(variants) == 0 {
		return nil
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, r := range rollups {
		if err := upsertSyncRollupExec(tx, r); err != nil {
			return err
		}
	}
	for _, v := range variants {
		if err := upsertSyncVariantRollupExec(tx, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func upsertSyncRollupExec(e sqlExecer, r model.SyncRollupRecord) error {
	updatedAt := r.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	updatedAtStr := formatLogTimestamp(updatedAt)
	supersededValue := 0
	if r.Superseded {
		supersededValue = 1
	}

	res, err := e.Exec(`
		INSERT INTO usage_hourly_rollups (
			hour_bucket, device_id, source, model, project,
			events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
			timed_output_tokens, duration_ms, timed_events, cost_usd,
			updated_at, superseded
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(hour_bucket, device_id, source, model, project) DO UPDATE SET
			events = excluded.events,
			input_tokens = excluded.input_tokens,
			cached_tokens = excluded.cached_tokens,
			cache_creation_tokens = excluded.cache_creation_tokens,
			output_tokens = excluded.output_tokens,
			timed_output_tokens = excluded.timed_output_tokens,
			duration_ms = excluded.duration_ms,
			timed_events = excluded.timed_events,
			cost_usd = excluded.cost_usd,
			updated_at = excluded.updated_at,
			superseded = excluded.superseded
		WHERE julianday(excluded.updated_at) >= julianday(usage_hourly_rollups.updated_at)
	`,
		r.HourBucket, r.DeviceID, r.Source, r.Model, r.Project,
		r.Events, r.InputTokens, r.CachedTokens, r.CacheCreationTokens, r.OutputTokens,
		r.TimedOutputTokens, r.DurationMS, r.TimedEvents, r.CostUSD,
		updatedAtStr, supersededValue,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		if _, err := e.Exec(`
			DELETE FROM usage_records
			WHERE COALESCE(device_id, 'local') = ?
				AND source = ?
				AND model = ?
				AND COALESCE(project, 'Default') = ?
				AND strftime('%Y-%m-%d %H', log_timestamp) = ?
				AND julianday(COALESCE(updated_at, timestamp, log_timestamp)) <= julianday(?)
		`, r.DeviceID, r.Source, r.Model, r.Project, r.HourBucket, updatedAtStr); err != nil {
			return err
		}
	}
	return nil
}

// UpsertSyncVariantRollup idempotently applies a cold model variant rollup
// received via LAN sync (replacing the bucket when updated_at >= existing).
func (d *DB) UpsertSyncVariantRollup(v model.SyncVariantRollupRecord) error {
	return upsertSyncVariantRollupExec(d.conn, v)
}

func upsertSyncVariantRollupExec(e sqlExecer, v model.SyncVariantRollupRecord) error {
	updatedAt := v.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	updatedAtStr := formatLogTimestamp(updatedAt)
	supersededValue := 0
	if v.Superseded {
		supersededValue = 1
	}

	_, err := e.Exec(`
		INSERT INTO usage_model_variants (
			hour_bucket, device_id, source, model, raw_model, model_enum,
			events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
			cost_usd, last_seen, updated_at, superseded
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(hour_bucket, device_id, source, model, raw_model, model_enum) DO UPDATE SET
			events = excluded.events,
			input_tokens = excluded.input_tokens,
			cached_tokens = excluded.cached_tokens,
			cache_creation_tokens = excluded.cache_creation_tokens,
			output_tokens = excluded.output_tokens,
			cost_usd = excluded.cost_usd,
			last_seen = excluded.last_seen,
			updated_at = excluded.updated_at,
			superseded = excluded.superseded
		WHERE julianday(excluded.updated_at) >= julianday(usage_model_variants.updated_at)
	`,
		v.HourBucket, v.DeviceID, v.Source, v.Model, v.RawModel, v.ModelEnum,
		v.Events, v.InputTokens, v.CachedTokens, v.CacheCreationTokens, v.OutputTokens,
		v.CostUSD, v.LastSeen, updatedAtStr, supersededValue,
	)
	return err
}
