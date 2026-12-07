package db

import (
	"database/sql"
	"strings"
	"time"
)

const cumulativeSessionUUIDPrefix = "codex-session:"
const sessionEpochMarker = "#epoch:"

func isCumulativeSessionUUID(uuid string) bool {
	return strings.HasPrefix(uuid, cumulativeSessionUUIDPrefix)
}

func baseCumulativeSessionUUID(uuid string) string {
	if idx := strings.Index(uuid, sessionEpochMarker); idx >= 0 {
		return uuid[:idx]
	}
	return uuid
}

// ArchiveColdUsage atomically folds active hot rows older than cutoff
// (both log_timestamp < cutoffHour and updated_at < cutoff) into cold rollups.
// Use ArchiveColdUsageWithUpdatedCutoff(logCutoff, time.Time{}) for initial
// migration or explicit compaction so freshly backfilled historical rows are
// archived immediately while recent superseded tombstones still remain for LAN sync.
func (d *DB) ArchiveColdUsage(cutoff time.Time) (ArchiveResult, error) {
	return d.ArchiveColdUsageWithUpdatedCutoff(cutoff, cutoff)
}

// ArchiveColdUsageWithUpdatedCutoff atomically folds active hot rows older than
// logCutoff (and older than updatedCutoff when non-zero) into usage_hourly_rollups,
// usage_model_variants (for Antigravity rows with variant metadata), and
// session_watermarks (for cumulative codex-session:* snapshots), deletes the
// archived rows and stale superseded rows (updated_at < logCutoff) from
// usage_records, and rebuilds usage_source_totals / usage_hourly_totals cleanly.
func (d *DB) ArchiveColdUsageWithUpdatedCutoff(logCutoff, updatedCutoff time.Time) (ArchiveResult, error) {
	logCutoffUTC := logCutoff.UTC()
	cutoffHour := formatHourBucket(logCutoffUTC.Truncate(time.Hour))
	logCutoffTS := formatLogTimestamp(logCutoffUTC)
	nowTS := formatLogTimestamp(time.Now().UTC())

	activeArchiveWhere := activeUsagePredicate + `
		AND strftime('%Y-%m-%d %H', log_timestamp) IS NOT NULL
		AND strftime('%Y-%m-%d %H', log_timestamp) < ?`
	activeArgs := []interface{}{cutoffHour}
	if !updatedCutoff.IsZero() {
		activeArchiveWhere += `
		AND julianday(COALESCE(updated_at, timestamp, log_timestamp)) < julianday(?)`
		activeArgs = append(activeArgs, formatLogTimestamp(updatedCutoff.UTC()))
	}

	const supersededPurgeWhere = `COALESCE(superseded, 0) != 0
		AND (strftime('%Y-%m-%d %H', log_timestamp) IS NULL OR strftime('%Y-%m-%d %H', log_timestamp) < ?)
		AND julianday(COALESCE(updated_at, timestamp, log_timestamp)) < julianday(?)`

	// Fast check to avoid unnecessary write-tx / trigger DDL on idle ticks.
	var eligibleActive, eligibleSuperseded int64
	if err := d.readConn.QueryRow(
		"SELECT COUNT(*) FROM usage_records WHERE "+activeArchiveWhere,
		activeArgs...,
	).Scan(&eligibleActive); err != nil {
		return ArchiveResult{}, err
	}
	if err := d.readConn.QueryRow(
		"SELECT COUNT(*) FROM usage_records WHERE "+supersededPurgeWhere,
		cutoffHour, logCutoffTS,
	).Scan(&eligibleSuperseded); err != nil {
		return ArchiveResult{}, err
	}
	if eligibleActive == 0 && eligibleSuperseded == 0 {
		return ArchiveResult{}, nil
	}

	tx, err := d.conn.Begin()
	if err != nil {
		return ArchiveResult{}, err
	}
	defer tx.Rollback()

	if err := dropAllSummaryTriggersExec(tx); err != nil {
		return ArchiveResult{}, err
	}

	var res ArchiveResult

	if eligibleActive > 0 {
		nowAndActiveArgs := make([]interface{}, 0, 1+len(activeArgs))
		nowAndActiveArgs = append(nowAndActiveArgs, nowTS)
		nowAndActiveArgs = append(nowAndActiveArgs, activeArgs...)

		// 1. Record cumulative session watermarks (codex-session:*) BEFORE deleting hot rows.
		wmResult, err := tx.Exec(`
			INSERT INTO session_watermarks (
				device_id, uuid, source, model, project,
				input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
				duration_ms, timed_output_tokens, cost_usd, generation, archived_at
			)
			SELECT
				COALESCE(device_id, 'local'),
				CASE
					WHEN instr(uuid, '`+sessionEpochMarker+`') > 0 THEN substr(uuid, 1, instr(uuid, '`+sessionEpochMarker+`') - 1)
					ELSE uuid
				END AS base_uuid,
				MAX(source),
				MAX(model),
				MAX(COALESCE(project, 'Default')),
				COALESCE(SUM(input_tokens), 0),
				COALESCE(SUM(cached_tokens), 0),
				COALESCE(SUM(cache_creation_tokens), 0),
				COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(duration_ms), 0),
				COALESCE(SUM(timed_output_tokens), 0),
				COALESCE(SUM(cost_usd), 0),
				1,
				?
			FROM usage_records
			WHERE `+activeArchiveWhere+`
				AND uuid LIKE '`+cumulativeSessionUUIDPrefix+`%'
			GROUP BY COALESCE(device_id, 'local'), base_uuid
			ON CONFLICT(device_id, uuid) DO UPDATE SET
				source = excluded.source,
				model = excluded.model,
				project = excluded.project,
				input_tokens = session_watermarks.input_tokens + excluded.input_tokens,
				cached_tokens = session_watermarks.cached_tokens + excluded.cached_tokens,
				cache_creation_tokens = session_watermarks.cache_creation_tokens + excluded.cache_creation_tokens,
				output_tokens = session_watermarks.output_tokens + excluded.output_tokens,
				duration_ms = session_watermarks.duration_ms + excluded.duration_ms,
				timed_output_tokens = session_watermarks.timed_output_tokens + excluded.timed_output_tokens,
				cost_usd = session_watermarks.cost_usd + excluded.cost_usd,
				generation = session_watermarks.generation + 1,
				archived_at = excluded.archived_at
		`, nowAndActiveArgs...)
		if err != nil {
			return ArchiveResult{}, err
		}
		res.WatermarksUpdated, _ = wmResult.RowsAffected()

		// 2. Fold active cold rows into usage_hourly_rollups.
		rollupResult, err := tx.Exec(`
			INSERT INTO usage_hourly_rollups (
				hour_bucket, device_id, source, model, project,
				events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
				timed_output_tokens, duration_ms, timed_events, cost_usd,
				updated_at, superseded
			)
			SELECT
				strftime('%Y-%m-%d %H', log_timestamp),
				COALESCE(device_id, 'local'),
				source,
				model,
				COALESCE(project, 'Default'),
				COUNT(*),
				COALESCE(SUM(input_tokens), 0),
				COALESCE(SUM(cached_tokens), 0),
				COALESCE(SUM(cache_creation_tokens), 0),
				COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(timed_output_tokens), 0),
				COALESCE(SUM(duration_ms), 0),
				COALESCE(SUM(CASE WHEN COALESCE(duration_ms, 0) > 0 THEN 1 ELSE 0 END), 0),
				COALESCE(SUM(cost_usd), 0),
				?,
				0
			FROM usage_records
			WHERE `+activeArchiveWhere+`
			GROUP BY
				strftime('%Y-%m-%d %H', log_timestamp),
				COALESCE(device_id, 'local'),
				source,
				model,
				COALESCE(project, 'Default')
			ON CONFLICT(hour_bucket, device_id, source, model, project) DO UPDATE SET
				events = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.events ELSE usage_hourly_rollups.events + excluded.events END,
				input_tokens = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.input_tokens ELSE usage_hourly_rollups.input_tokens + excluded.input_tokens END,
				cached_tokens = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.cached_tokens ELSE usage_hourly_rollups.cached_tokens + excluded.cached_tokens END,
				cache_creation_tokens = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.cache_creation_tokens ELSE usage_hourly_rollups.cache_creation_tokens + excluded.cache_creation_tokens END,
				output_tokens = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.output_tokens ELSE usage_hourly_rollups.output_tokens + excluded.output_tokens END,
				timed_output_tokens = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.timed_output_tokens ELSE usage_hourly_rollups.timed_output_tokens + excluded.timed_output_tokens END,
				duration_ms = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.duration_ms ELSE usage_hourly_rollups.duration_ms + excluded.duration_ms END,
				timed_events = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.timed_events ELSE usage_hourly_rollups.timed_events + excluded.timed_events END,
				cost_usd = CASE WHEN usage_hourly_rollups.superseded != 0 THEN excluded.cost_usd ELSE usage_hourly_rollups.cost_usd + excluded.cost_usd END,
				updated_at = excluded.updated_at,
				superseded = 0
		`, nowAndActiveArgs...)
		if err != nil {
			return ArchiveResult{}, err
		}
		res.RollupBuckets, _ = rollupResult.RowsAffected()

		// 3. Fold Antigravity variant rows into usage_model_variants.
		variantResult, err := tx.Exec(`
			INSERT INTO usage_model_variants (
				hour_bucket, device_id, source, model, raw_model, model_enum,
				events, input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
				cost_usd, last_seen, updated_at, superseded
			)
			SELECT
				strftime('%Y-%m-%d %H', log_timestamp),
				COALESCE(device_id, 'local'),
				source,
				model,
				COALESCE(raw_model, ''),
				COALESCE(model_enum, ''),
				COUNT(*),
				COALESCE(SUM(input_tokens), 0),
				COALESCE(SUM(cached_tokens), 0),
				COALESCE(SUM(cache_creation_tokens), 0),
				COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(cost_usd), 0),
				MAX(strftime('%Y-%m-%dT%H:%M:%SZ', log_timestamp)),
				?,
				0
			FROM usage_records
			WHERE `+activeArchiveWhere+`
				AND source = '`+antigravitySourceName+`'
				AND (COALESCE(raw_model, '') != '' OR COALESCE(model_enum, '') != '')
			GROUP BY
				strftime('%Y-%m-%d %H', log_timestamp),
				COALESCE(device_id, 'local'),
				source,
				model,
				COALESCE(raw_model, ''),
				COALESCE(model_enum, '')
			ON CONFLICT(hour_bucket, device_id, source, model, raw_model, model_enum) DO UPDATE SET
				events = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.events ELSE usage_model_variants.events + excluded.events END,
				input_tokens = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.input_tokens ELSE usage_model_variants.input_tokens + excluded.input_tokens END,
				cached_tokens = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.cached_tokens ELSE usage_model_variants.cached_tokens + excluded.cached_tokens END,
				cache_creation_tokens = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.cache_creation_tokens ELSE usage_model_variants.cache_creation_tokens + excluded.cache_creation_tokens END,
				output_tokens = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.output_tokens ELSE usage_model_variants.output_tokens + excluded.output_tokens END,
				cost_usd = CASE WHEN usage_model_variants.superseded != 0 THEN excluded.cost_usd ELSE usage_model_variants.cost_usd + excluded.cost_usd END,
				last_seen = CASE
					WHEN usage_model_variants.superseded != 0 THEN excluded.last_seen
					WHEN excluded.last_seen > usage_model_variants.last_seen THEN excluded.last_seen
					ELSE usage_model_variants.last_seen
				END,
				updated_at = excluded.updated_at,
				superseded = 0
		`, nowAndActiveArgs...)
		if err != nil {
			return ArchiveResult{}, err
		}
		res.VariantBuckets, _ = variantResult.RowsAffected()

		// 4. Delete archived active rows from hot usage_records.
		delActive, err := tx.Exec(
			"DELETE FROM usage_records WHERE "+activeArchiveWhere,
			activeArgs...,
		)
		if err != nil {
			return ArchiveResult{}, err
		}
		res.ArchivedRows, _ = delActive.RowsAffected()
	}

	if eligibleSuperseded > 0 {
		// 5. Purge stale superseded tombstones older than logCutoff from usage_records.
		delSup, err := tx.Exec(
			"DELETE FROM usage_records WHERE "+supersededPurgeWhere,
			cutoffHour, logCutoffTS,
		)
		if err != nil {
			return ArchiveResult{}, err
		}
		res.PurgedSuperseded, _ = delSup.RowsAffected()
	}

	// 6. Recreate summary triggers and rebuild both summary tables cleanly (zero float drift).
	if err := createAllSummaryTriggersExec(tx); err != nil {
		return ArchiveResult{}, err
	}
	if err := rebuildSourceTotalsSummaryExec(tx); err != nil {
		return ArchiveResult{}, err
	}
	if err := rebuildHourlyTotalsSummaryExec(tx); err != nil {
		return ArchiveResult{}, err
	}

	if err := tx.Commit(); err != nil {
		return ArchiveResult{}, err
	}
	return res, nil
}

// CompactAndVacuum checkpoints the WAL, vacuums the database to reclaim disk
// space from deleted hot rows/indexes, and truncates the WAL again.
func (d *DB) CompactAndVacuum() error {
	if _, err := d.conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	if _, err := d.conn.Exec("VACUUM"); err != nil {
		return err
	}
	if _, err := d.conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	return nil
}

// RunHotColdMigrationIfNeeded runs the one-time hot-cold tiering migration
// gated by HotColdTierMigrationKey: drops obsolete heavy indexes, archives
// ALL active rows older than cutoff (including freshly backfilled rows) while
// preserving recent superseded tombstones, runs CompactAndVacuum, and marks
// the migration done.
func (d *DB) RunHotColdMigrationIfNeeded(cutoff time.Time) (ArchiveResult, bool, error) {
	var done int64
	err := d.readConn.QueryRow(
		"SELECT byte_offset FROM scan_offsets WHERE file_path = ?",
		HotColdTierMigrationKey,
	).Scan(&done)
	if err == nil && done == 1 {
		return ArchiveResult{}, false, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return ArchiveResult{}, false, err
	}

	if err := dropObsoleteUsageIndexes(d.conn); err != nil {
		return ArchiveResult{}, false, err
	}
	_, _ = d.conn.Exec("PRAGMA wal_checkpoint(TRUNCATE)")

	res, err := d.ArchiveColdUsageWithUpdatedCutoff(cutoff, time.Time{})
	if err != nil {
		return ArchiveResult{}, false, err
	}
	if err := d.CompactAndVacuum(); err != nil {
		return res, false, err
	}
	if err := d.SetOffset(HotColdTierMigrationKey, 1); err != nil {
		return res, false, err
	}
	return res, true, nil
}

// SupersedeLegacyAntigravityRPCByOffsetPrefix marks local legacy Antigravity RPC
// rows (file_path = 'agy://<cascadeID>') as superseded for every cascadeID that
// has been backfilled via convdb (recorded in scan_offsets under offsetPrefix).
// Remote devices and non-backfilled cascades are left untouched.
func (d *DB) SupersedeLegacyAntigravityRPCByOffsetPrefix(deviceID string, offsetPrefix string) (int64, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || offsetPrefix == "" {
		return 0, nil
	}
	nowTS := formatLogTimestamp(time.Now().UTC())
	result, err := d.conn.Exec(`
		UPDATE usage_records
		SET superseded = 1, updated_at = ?
		WHERE source = ?
			AND device_id = ?
			AND `+activeUsagePredicate+`
			AND file_path IN (
				SELECT 'agy://' || substr(file_path, ?)
				FROM scan_offsets
				WHERE file_path LIKE ?
			)
	`, nowTS, antigravitySourceName, deviceID, len(offsetPrefix)+1, offsetPrefix+"%")
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
