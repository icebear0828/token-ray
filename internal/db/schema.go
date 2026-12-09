package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

const logTimestampLayout = "2006-01-02T15:04:05.000000000Z"
const hourBucketLayout = "2006-01-02 15"
const activeUsagePredicate = "COALESCE(superseded, 0) = 0"
const antigravitySourceName = "Antigravity"
const sourceTotalsSummaryMigrationKey = "migration:source-totals-summary-v4"
const hourlyTotalsSummaryMigrationKey = "migration:hourly-totals-summary-v2"

// DefaultHotRetention is the hot-tier retention window kept in usage_records.
const DefaultHotRetention = 48 * time.Hour

// HotColdTierMigrationKey gates the one-time initial archive + VACUUM pass.
const HotColdTierMigrationKey = "migration:hot-cold-tier-v1"

var errInvalidLogTimestamp = errors.New("invalid log timestamp")

var obsoleteUsageIndexes = []string{
	"idx_usage_uuid",
	"idx_usage_device",
	"idx_usage_active_source_log_ts",
	"idx_usage_active_device_source_log_ts",
	"idx_usage_active_log_jd",
	"idx_usage_active_device_log_jd",
	"idx_usage_active_source_log_jd",
	"idx_usage_active_device_source_log_jd",
	"idx_usage_active_source_model",
	"idx_usage_active_source_project",
	"idx_usage_needs_project_backfill",
	"idx_usage_zero_cost_tokens",
}

func initSchema(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	schema := `
	CREATE TABLE IF NOT EXISTS usage_records (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		log_timestamp DATETIME,
		source TEXT NOT NULL,
		model TEXT NOT NULL,
		raw_model TEXT DEFAULT '',
		model_enum TEXT DEFAULT '',
		project TEXT DEFAULT 'Default',
		input_tokens INTEGER NOT NULL,
		cached_tokens INTEGER NOT NULL,
		cache_creation_tokens INTEGER DEFAULT 0,
		output_tokens INTEGER NOT NULL,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		timed_output_tokens INTEGER NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL,
		file_path TEXT DEFAULT '',
		device_id TEXT DEFAULT 'local',
		uuid TEXT,
		superseded INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS usage_hourly_rollups (
		hour_bucket TEXT NOT NULL,
		device_id TEXT NOT NULL,
		source TEXT NOT NULL,
		model TEXT NOT NULL,
		project TEXT NOT NULL DEFAULT 'Default',
		events INTEGER NOT NULL,
		input_tokens INTEGER NOT NULL,
		cached_tokens INTEGER NOT NULL,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL,
		timed_output_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		timed_events INTEGER NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL,
		updated_at DATETIME NOT NULL,
		superseded INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (hour_bucket, device_id, source, model, project)
	);

	CREATE TABLE IF NOT EXISTS usage_model_variants (
		hour_bucket TEXT NOT NULL,
		device_id TEXT NOT NULL,
		source TEXT NOT NULL,
		model TEXT NOT NULL,
		raw_model TEXT NOT NULL,
		model_enum TEXT NOT NULL DEFAULT '',
		events INTEGER NOT NULL,
		input_tokens INTEGER NOT NULL,
		cached_tokens INTEGER NOT NULL,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL,
		cost_usd REAL NOT NULL,
		last_seen DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		superseded INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (hour_bucket, device_id, source, model, raw_model, model_enum)
	);

	CREATE TABLE IF NOT EXISTS session_watermarks (
		device_id TEXT NOT NULL,
		uuid TEXT NOT NULL,
		source TEXT NOT NULL,
		model TEXT NOT NULL,
		project TEXT NOT NULL DEFAULT 'Default',
		input_tokens INTEGER NOT NULL DEFAULT 0,
		cached_tokens INTEGER NOT NULL DEFAULT 0,
		cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		timed_output_tokens INTEGER NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL DEFAULT 0,
		generation INTEGER NOT NULL DEFAULT 1,
		archived_at DATETIME NOT NULL,
		PRIMARY KEY (device_id, uuid)
	);

	CREATE TABLE IF NOT EXISTS scan_offsets (
		file_path TEXT PRIMARY KEY,
		byte_offset INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS known_dirs (
		dir_path TEXT PRIMARY KEY,
		last_seen DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS device_aliases (
		device_id TEXT PRIMARY KEY,
		display_name TEXT NOT NULL
	);

	CREATE TABLE IF NOT EXISTS usage_source_totals (
		device_id TEXT NOT NULL,
		source TEXT NOT NULL,
		events INTEGER NOT NULL,
		input_tokens INTEGER NOT NULL,
		cached_tokens INTEGER NOT NULL,
		cache_creation_tokens INTEGER NOT NULL,
		output_tokens INTEGER NOT NULL,
		timed_output_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		timed_events INTEGER NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL,
		PRIMARY KEY (device_id, source)
	);

	CREATE TABLE IF NOT EXISTS usage_hourly_totals (
		hour_bucket TEXT NOT NULL,
		device_id TEXT NOT NULL,
		source TEXT NOT NULL,
		events INTEGER NOT NULL,
		input_tokens INTEGER NOT NULL,
		cached_tokens INTEGER NOT NULL,
		cache_creation_tokens INTEGER NOT NULL,
		output_tokens INTEGER NOT NULL,
		timed_output_tokens INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		timed_events INTEGER NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL,
		PRIMARY KEY (hour_bucket, device_id, source)
	);
	`
	if _, err := tx.Exec(schema); err != nil {
		return err
	}

	// Lightweight column migrations for existing tables. Only run ALTER TABLE
	// when a column is actually missing.
	if err := ensureTableColumnsTx(tx, "usage_records", []struct{ name, ddl string }{
		{"device_id", "ALTER TABLE usage_records ADD COLUMN device_id TEXT DEFAULT 'local'"},
		{"cache_creation_tokens", "ALTER TABLE usage_records ADD COLUMN cache_creation_tokens INTEGER DEFAULT 0"},
		{"uuid", "ALTER TABLE usage_records ADD COLUMN uuid TEXT"},
		{"project", "ALTER TABLE usage_records ADD COLUMN project TEXT DEFAULT 'Default'"},
		{"superseded", "ALTER TABLE usage_records ADD COLUMN superseded INTEGER DEFAULT 0"},
		{"updated_at", "ALTER TABLE usage_records ADD COLUMN updated_at DATETIME"},
		{"duration_ms", "ALTER TABLE usage_records ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0"},
		{"timed_output_tokens", "ALTER TABLE usage_records ADD COLUMN timed_output_tokens INTEGER NOT NULL DEFAULT 0"},
		{"raw_model", "ALTER TABLE usage_records ADD COLUMN raw_model TEXT DEFAULT ''"},
		{"model_enum", "ALTER TABLE usage_records ADD COLUMN model_enum TEXT DEFAULT ''"},
	}); err != nil {
		return err
	}
	if err := ensureTableColumnsTx(tx, "usage_source_totals", []struct{ name, ddl string }{
		{"timed_output_tokens", "ALTER TABLE usage_source_totals ADD COLUMN timed_output_tokens INTEGER NOT NULL DEFAULT 0"},
		{"duration_ms", "ALTER TABLE usage_source_totals ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0"},
		{"timed_events", "ALTER TABLE usage_source_totals ADD COLUMN timed_events INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return err
	}

	if err := ensureUpdatedAtBackfillTx(tx); err != nil {
		return err
	}
	if err := dropObsoleteUsageIndexesExec(tx); err != nil {
		return err
	}

	// Keep minimal indexes on the hot usage_records table + compact indexes on cold rollup tables.
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS idx_usage_log_ts ON usage_records(log_timestamp)",
		"CREATE INDEX IF NOT EXISTS idx_usage_hot_log_jd ON usage_records(julianday(log_timestamp)) WHERE COALESCE(superseded, 0) = 0",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_usage_device_uuid ON usage_records(device_id, uuid) WHERE uuid IS NOT NULL AND uuid != ''",
		"CREATE INDEX IF NOT EXISTS idx_usage_active_updated_at ON usage_records(julianday(COALESCE(updated_at, timestamp, log_timestamp)))",
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_rollups_device_hour ON usage_hourly_rollups(device_id, hour_bucket) WHERE COALESCE(superseded, 0) = 0",
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_rollups_source_hour ON usage_hourly_rollups(source, hour_bucket) WHERE COALESCE(superseded, 0) = 0",
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_rollups_updated_at ON usage_hourly_rollups(julianday(updated_at))",
		"CREATE INDEX IF NOT EXISTS idx_usage_model_variants_lookup ON usage_model_variants(source, model, hour_bucket) WHERE COALESCE(superseded, 0) = 0",
		"CREATE INDEX IF NOT EXISTS idx_usage_model_variants_device_hour ON usage_model_variants(device_id, hour_bucket) WHERE COALESCE(superseded, 0) = 0",
		"CREATE INDEX IF NOT EXISTS idx_usage_model_variants_updated_at ON usage_model_variants(julianday(updated_at))",
	} {
		if err := execMigrationExec(tx, stmt, false); err != nil {
			return err
		}
	}
	if err := ensurePartialDedupIndexTx(tx); err != nil {
		return err
	}
	if err := ensureSourceTotalsSummaryTx(tx); err != nil {
		return err
	}
	if err := ensureHourlyTotalsSummaryTx(tx); err != nil {
		return err
	}

	return tx.Commit()
}

func ensureTableColumnsTx(tx *sql.Tx, table string, cols []struct{ name, ddl string }) error {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, c := range cols {
		if existing[c.name] {
			continue
		}
		if err := execMigrationExec(tx, c.ddl, true); err != nil {
			return err
		}
	}
	return nil
}

func dropObsoleteUsageIndexes(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := dropObsoleteUsageIndexesExec(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func dropObsoleteUsageIndexesExec(e sqlExecer) error {
	for _, idx := range obsoleteUsageIndexes {
		if err := execMigrationExec(e, "DROP INDEX IF EXISTS "+idx, false); err != nil {
			return err
		}
	}
	return nil
}

func ensureUpdatedAtBackfillTx(tx *sql.Tx) error {
	const migrationKey = "migration:backfill-updated-at-v1"
	var done int64
	err := tx.QueryRow("SELECT byte_offset FROM scan_offsets WHERE file_path = ?", migrationKey).Scan(&done)
	if err == nil && done == 1 {
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if _, err := tx.Exec("UPDATE usage_records SET updated_at = COALESCE(timestamp, log_timestamp, CURRENT_TIMESTAMP) WHERE updated_at IS NULL OR updated_at = ''"); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO scan_offsets (file_path, byte_offset) VALUES (?, 1)
	ON CONFLICT(file_path) DO UPDATE SET byte_offset = excluded.byte_offset`, migrationKey)
	return err
}

func execMigrationExec(e sqlExecer, stmt string, ignoreDuplicateColumn bool) error {
	_, err := e.Exec(stmt)
	if err == nil {
		return nil
	}
	if ignoreDuplicateColumn && strings.Contains(err.Error(), "duplicate column name") {
		return nil
	}
	return err
}

func ensurePartialDedupIndexTx(tx *sql.Tx) error {
	const migrationKey = "migration:partial-dedup-index-v2"
	var done int64
	err := tx.QueryRow("SELECT byte_offset FROM scan_offsets WHERE file_path = ?", migrationKey).Scan(&done)
	if err == nil && done == 1 {
		return nil
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if _, err := tx.Exec("DROP INDEX IF EXISTS idx_usage_dedup"); err != nil {
		return err
	}
	if _, err := tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_usage_dedup ON usage_records(log_timestamp, file_path, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, device_id) WHERE (uuid IS NULL OR uuid = '') AND COALESCE(superseded, 0) = 0"); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO scan_offsets (file_path, byte_offset) VALUES (?, 1)
	ON CONFLICT(file_path) DO UPDATE SET byte_offset = excluded.byte_offset`, migrationKey)
	return err
}

func formatLogTimestamp(ts time.Time) string {
	return ts.UTC().Format(logTimestampLayout)
}

func formatHourBucket(ts time.Time) string {
	return ts.UTC().Format(hourBucketLayout)
}

func isHourAligned(ts time.Time) bool {
	u := ts.UTC()
	return u.Equal(u.Truncate(time.Hour))
}

func parseLogTimestamp(value string) (time.Time, error) {
	for _, layout := range []string{
		logTimestampLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02 15:04:05",
		hourBucketLayout,
	} {
		if ts, err := time.Parse(layout, value); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, errInvalidLogTimestamp
}
