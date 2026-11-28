package db

import (
	"cmp"
	"database/sql"
	"slices"
	"time"
)

func ensureSourceTotalsSummary(conn *sql.DB) error {
	if err := execMigration(conn, "CREATE INDEX IF NOT EXISTS idx_usage_source_totals_source ON usage_source_totals(source)", false); err != nil {
		return err
	}

	var done int64
	err := conn.QueryRow("SELECT byte_offset FROM scan_offsets WHERE file_path = ?", sourceTotalsSummaryMigrationKey).Scan(&done)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	recreate := err == sql.ErrNoRows || done != 1
	if err := ensureSourceTotalsSummaryTriggers(conn, recreate); err != nil {
		return err
	}
	if !recreate {
		return nil
	}
	if err := rebuildSourceTotalsSummary(conn); err != nil {
		return err
	}
	_, err = conn.Exec(`INSERT INTO scan_offsets (file_path, byte_offset) VALUES (?, 1)
	ON CONFLICT(file_path) DO UPDATE SET byte_offset = excluded.byte_offset`, sourceTotalsSummaryMigrationKey)
	return err
}

func ensureSourceTotalsSummaryTriggers(conn *sql.DB, recreate bool) error {
	if recreate {
		for _, stmt := range []string{
			"DROP TRIGGER IF EXISTS trg_usage_source_totals_insert",
			"DROP TRIGGER IF EXISTS trg_usage_source_totals_delete",
			"DROP TRIGGER IF EXISTS trg_usage_source_totals_update_remove",
			"DROP TRIGGER IF EXISTS trg_usage_source_totals_update_add",
		} {
			if err := execMigration(conn, stmt, false); err != nil {
				return err
			}
		}
	}

	for _, stmt := range []string{
		`CREATE TRIGGER IF NOT EXISTS trg_usage_source_totals_insert
		AFTER INSERT ON usage_records
		WHEN COALESCE(NEW.superseded, 0) = 0
		BEGIN
			INSERT INTO usage_source_totals (
				device_id, source, events, input_tokens, cached_tokens,
				cache_creation_tokens, output_tokens,
				timed_output_tokens, duration_ms, timed_events, cost_usd
			)
			VALUES (
				COALESCE(NEW.device_id, 'local'), NEW.source, 1,
				COALESCE(NEW.input_tokens, 0), COALESCE(NEW.cached_tokens, 0),
				COALESCE(NEW.cache_creation_tokens, 0), COALESCE(NEW.output_tokens, 0),
				COALESCE(NEW.timed_output_tokens, 0), COALESCE(NEW.duration_ms, 0),
				CASE WHEN COALESCE(NEW.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				COALESCE(NEW.cost_usd, 0)
			)
			ON CONFLICT(device_id, source) DO UPDATE SET
				events = usage_source_totals.events + excluded.events,
				input_tokens = usage_source_totals.input_tokens + excluded.input_tokens,
				cached_tokens = usage_source_totals.cached_tokens + excluded.cached_tokens,
				cache_creation_tokens = usage_source_totals.cache_creation_tokens + excluded.cache_creation_tokens,
				output_tokens = usage_source_totals.output_tokens + excluded.output_tokens,
				timed_output_tokens = usage_source_totals.timed_output_tokens + excluded.timed_output_tokens,
				duration_ms = usage_source_totals.duration_ms + excluded.duration_ms,
				timed_events = usage_source_totals.timed_events + excluded.timed_events,
				cost_usd = usage_source_totals.cost_usd + excluded.cost_usd;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_source_totals_delete
		AFTER DELETE ON usage_records
		WHEN COALESCE(OLD.superseded, 0) = 0
		BEGIN
			UPDATE usage_source_totals SET
				events = events - 1,
				input_tokens = input_tokens - COALESCE(OLD.input_tokens, 0),
				cached_tokens = cached_tokens - COALESCE(OLD.cached_tokens, 0),
				cache_creation_tokens = cache_creation_tokens - COALESCE(OLD.cache_creation_tokens, 0),
				output_tokens = output_tokens - COALESCE(OLD.output_tokens, 0),
				timed_output_tokens = timed_output_tokens - COALESCE(OLD.timed_output_tokens, 0),
				duration_ms = duration_ms - COALESCE(OLD.duration_ms, 0),
				timed_events = timed_events - CASE WHEN COALESCE(OLD.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				cost_usd = cost_usd - COALESCE(OLD.cost_usd, 0)
			WHERE device_id = COALESCE(OLD.device_id, 'local') AND source = OLD.source;
			DELETE FROM usage_source_totals
			WHERE device_id = COALESCE(OLD.device_id, 'local') AND source = OLD.source AND events <= 0;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_source_totals_update_remove
		AFTER UPDATE ON usage_records
		WHEN COALESCE(OLD.superseded, 0) = 0
			AND (
				COALESCE(NEW.superseded, 0) != 0
				OR COALESCE(OLD.device_id, 'local') IS NOT COALESCE(NEW.device_id, 'local')
				OR OLD.source IS NOT NEW.source
				OR COALESCE(OLD.input_tokens, 0) IS NOT COALESCE(NEW.input_tokens, 0)
				OR COALESCE(OLD.cached_tokens, 0) IS NOT COALESCE(NEW.cached_tokens, 0)
				OR COALESCE(OLD.cache_creation_tokens, 0) IS NOT COALESCE(NEW.cache_creation_tokens, 0)
				OR COALESCE(OLD.output_tokens, 0) IS NOT COALESCE(NEW.output_tokens, 0)
				OR COALESCE(OLD.timed_output_tokens, 0) IS NOT COALESCE(NEW.timed_output_tokens, 0)
				OR COALESCE(OLD.duration_ms, 0) IS NOT COALESCE(NEW.duration_ms, 0)
				OR COALESCE(OLD.cost_usd, 0) IS NOT COALESCE(NEW.cost_usd, 0)
			)
		BEGIN
			UPDATE usage_source_totals SET
				events = events - 1,
				input_tokens = input_tokens - COALESCE(OLD.input_tokens, 0),
				cached_tokens = cached_tokens - COALESCE(OLD.cached_tokens, 0),
				cache_creation_tokens = cache_creation_tokens - COALESCE(OLD.cache_creation_tokens, 0),
				output_tokens = output_tokens - COALESCE(OLD.output_tokens, 0),
				timed_output_tokens = timed_output_tokens - COALESCE(OLD.timed_output_tokens, 0),
				duration_ms = duration_ms - COALESCE(OLD.duration_ms, 0),
				timed_events = timed_events - CASE WHEN COALESCE(OLD.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				cost_usd = cost_usd - COALESCE(OLD.cost_usd, 0)
			WHERE device_id = COALESCE(OLD.device_id, 'local') AND source = OLD.source;
			DELETE FROM usage_source_totals
			WHERE device_id = COALESCE(OLD.device_id, 'local') AND source = OLD.source AND events <= 0;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_source_totals_update_add
		AFTER UPDATE ON usage_records
		WHEN COALESCE(NEW.superseded, 0) = 0
			AND (
				COALESCE(OLD.superseded, 0) != 0
				OR COALESCE(OLD.device_id, 'local') IS NOT COALESCE(NEW.device_id, 'local')
				OR OLD.source IS NOT NEW.source
				OR COALESCE(OLD.input_tokens, 0) IS NOT COALESCE(NEW.input_tokens, 0)
				OR COALESCE(OLD.cached_tokens, 0) IS NOT COALESCE(NEW.cached_tokens, 0)
				OR COALESCE(OLD.cache_creation_tokens, 0) IS NOT COALESCE(NEW.cache_creation_tokens, 0)
				OR COALESCE(OLD.output_tokens, 0) IS NOT COALESCE(NEW.output_tokens, 0)
				OR COALESCE(OLD.timed_output_tokens, 0) IS NOT COALESCE(NEW.timed_output_tokens, 0)
				OR COALESCE(OLD.duration_ms, 0) IS NOT COALESCE(NEW.duration_ms, 0)
				OR COALESCE(OLD.cost_usd, 0) IS NOT COALESCE(NEW.cost_usd, 0)
			)
		BEGIN
			INSERT INTO usage_source_totals (
				device_id, source, events, input_tokens, cached_tokens,
				cache_creation_tokens, output_tokens,
				timed_output_tokens, duration_ms, timed_events, cost_usd
			)
			VALUES (
				COALESCE(NEW.device_id, 'local'), NEW.source, 1,
				COALESCE(NEW.input_tokens, 0), COALESCE(NEW.cached_tokens, 0),
				COALESCE(NEW.cache_creation_tokens, 0), COALESCE(NEW.output_tokens, 0),
				COALESCE(NEW.timed_output_tokens, 0), COALESCE(NEW.duration_ms, 0),
				CASE WHEN COALESCE(NEW.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				COALESCE(NEW.cost_usd, 0)
			)
			ON CONFLICT(device_id, source) DO UPDATE SET
				events = usage_source_totals.events + excluded.events,
				input_tokens = usage_source_totals.input_tokens + excluded.input_tokens,
				cached_tokens = usage_source_totals.cached_tokens + excluded.cached_tokens,
				cache_creation_tokens = usage_source_totals.cache_creation_tokens + excluded.cache_creation_tokens,
				output_tokens = usage_source_totals.output_tokens + excluded.output_tokens,
				timed_output_tokens = usage_source_totals.timed_output_tokens + excluded.timed_output_tokens,
				duration_ms = usage_source_totals.duration_ms + excluded.duration_ms,
				timed_events = usage_source_totals.timed_events + excluded.timed_events,
				cost_usd = usage_source_totals.cost_usd + excluded.cost_usd;
		END`,
	} {
		if err := execMigration(conn, stmt, false); err != nil {
			return err
		}
	}
	return nil
}

func ensureHourlyTotalsSummary(conn *sql.DB) error {
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_totals_device_hour ON usage_hourly_totals(device_id, hour_bucket)",
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_totals_source_hour ON usage_hourly_totals(source, hour_bucket)",
		"CREATE INDEX IF NOT EXISTS idx_usage_hourly_totals_device_source_hour ON usage_hourly_totals(device_id, source, hour_bucket)",
	} {
		if err := execMigration(conn, stmt, false); err != nil {
			return err
		}
	}

	var done int64
	err := conn.QueryRow("SELECT byte_offset FROM scan_offsets WHERE file_path = ?", hourlyTotalsSummaryMigrationKey).Scan(&done)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	recreate := err == sql.ErrNoRows || done != 1
	if err := ensureHourlyTotalsSummaryTriggers(conn, recreate); err != nil {
		return err
	}
	if !recreate {
		return nil
	}
	if err := rebuildHourlyTotalsSummary(conn); err != nil {
		return err
	}
	_, err = conn.Exec(`INSERT INTO scan_offsets (file_path, byte_offset) VALUES (?, 1)
	ON CONFLICT(file_path) DO UPDATE SET byte_offset = excluded.byte_offset`, hourlyTotalsSummaryMigrationKey)
	return err
}

func ensureHourlyTotalsSummaryTriggers(conn *sql.DB, recreate bool) error {
	if recreate {
		for _, stmt := range []string{
			"DROP TRIGGER IF EXISTS trg_usage_hourly_totals_insert",
			"DROP TRIGGER IF EXISTS trg_usage_hourly_totals_delete",
			"DROP TRIGGER IF EXISTS trg_usage_hourly_totals_update_remove",
			"DROP TRIGGER IF EXISTS trg_usage_hourly_totals_update_add",
		} {
			if err := execMigration(conn, stmt, false); err != nil {
				return err
			}
		}
	}

	for _, stmt := range []string{
		`CREATE TRIGGER IF NOT EXISTS trg_usage_hourly_totals_insert
		AFTER INSERT ON usage_records
		WHEN COALESCE(NEW.superseded, 0) = 0
			AND strftime('%Y-%m-%d %H', NEW.log_timestamp) IS NOT NULL
		BEGIN
			INSERT INTO usage_hourly_totals (
				hour_bucket, device_id, source, events, input_tokens, cached_tokens,
				cache_creation_tokens, output_tokens,
				timed_output_tokens, duration_ms, timed_events, cost_usd
			)
			VALUES (
				strftime('%Y-%m-%d %H', NEW.log_timestamp),
				COALESCE(NEW.device_id, 'local'), NEW.source, 1,
				COALESCE(NEW.input_tokens, 0), COALESCE(NEW.cached_tokens, 0),
				COALESCE(NEW.cache_creation_tokens, 0), COALESCE(NEW.output_tokens, 0),
				COALESCE(NEW.timed_output_tokens, 0), COALESCE(NEW.duration_ms, 0),
				CASE WHEN COALESCE(NEW.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				COALESCE(NEW.cost_usd, 0)
			)
			ON CONFLICT(hour_bucket, device_id, source) DO UPDATE SET
				events = usage_hourly_totals.events + excluded.events,
				input_tokens = usage_hourly_totals.input_tokens + excluded.input_tokens,
				cached_tokens = usage_hourly_totals.cached_tokens + excluded.cached_tokens,
				cache_creation_tokens = usage_hourly_totals.cache_creation_tokens + excluded.cache_creation_tokens,
				output_tokens = usage_hourly_totals.output_tokens + excluded.output_tokens,
				timed_output_tokens = usage_hourly_totals.timed_output_tokens + excluded.timed_output_tokens,
				duration_ms = usage_hourly_totals.duration_ms + excluded.duration_ms,
				timed_events = usage_hourly_totals.timed_events + excluded.timed_events,
				cost_usd = usage_hourly_totals.cost_usd + excluded.cost_usd;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_hourly_totals_delete
		AFTER DELETE ON usage_records
		WHEN COALESCE(OLD.superseded, 0) = 0
			AND strftime('%Y-%m-%d %H', OLD.log_timestamp) IS NOT NULL
		BEGIN
			UPDATE usage_hourly_totals SET
				events = events - 1,
				input_tokens = input_tokens - COALESCE(OLD.input_tokens, 0),
				cached_tokens = cached_tokens - COALESCE(OLD.cached_tokens, 0),
				cache_creation_tokens = cache_creation_tokens - COALESCE(OLD.cache_creation_tokens, 0),
				output_tokens = output_tokens - COALESCE(OLD.output_tokens, 0),
				timed_output_tokens = timed_output_tokens - COALESCE(OLD.timed_output_tokens, 0),
				duration_ms = duration_ms - COALESCE(OLD.duration_ms, 0),
				timed_events = timed_events - CASE WHEN COALESCE(OLD.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				cost_usd = cost_usd - COALESCE(OLD.cost_usd, 0)
			WHERE hour_bucket = strftime('%Y-%m-%d %H', OLD.log_timestamp)
				AND device_id = COALESCE(OLD.device_id, 'local')
				AND source = OLD.source;
			DELETE FROM usage_hourly_totals
			WHERE hour_bucket = strftime('%Y-%m-%d %H', OLD.log_timestamp)
				AND device_id = COALESCE(OLD.device_id, 'local')
				AND source = OLD.source
				AND events <= 0;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_hourly_totals_update_remove
		AFTER UPDATE ON usage_records
		WHEN COALESCE(OLD.superseded, 0) = 0
			AND strftime('%Y-%m-%d %H', OLD.log_timestamp) IS NOT NULL
			AND (
				COALESCE(NEW.superseded, 0) != 0
				OR strftime('%Y-%m-%d %H', OLD.log_timestamp) IS NOT strftime('%Y-%m-%d %H', NEW.log_timestamp)
				OR COALESCE(OLD.device_id, 'local') IS NOT COALESCE(NEW.device_id, 'local')
				OR OLD.source IS NOT NEW.source
				OR COALESCE(OLD.input_tokens, 0) IS NOT COALESCE(NEW.input_tokens, 0)
				OR COALESCE(OLD.cached_tokens, 0) IS NOT COALESCE(NEW.cached_tokens, 0)
				OR COALESCE(OLD.cache_creation_tokens, 0) IS NOT COALESCE(NEW.cache_creation_tokens, 0)
				OR COALESCE(OLD.output_tokens, 0) IS NOT COALESCE(NEW.output_tokens, 0)
				OR COALESCE(OLD.timed_output_tokens, 0) IS NOT COALESCE(NEW.timed_output_tokens, 0)
				OR COALESCE(OLD.duration_ms, 0) IS NOT COALESCE(NEW.duration_ms, 0)
				OR COALESCE(OLD.cost_usd, 0) IS NOT COALESCE(NEW.cost_usd, 0)
			)
		BEGIN
			UPDATE usage_hourly_totals SET
				events = events - 1,
				input_tokens = input_tokens - COALESCE(OLD.input_tokens, 0),
				cached_tokens = cached_tokens - COALESCE(OLD.cached_tokens, 0),
				cache_creation_tokens = cache_creation_tokens - COALESCE(OLD.cache_creation_tokens, 0),
				output_tokens = output_tokens - COALESCE(OLD.output_tokens, 0),
				timed_output_tokens = timed_output_tokens - COALESCE(OLD.timed_output_tokens, 0),
				duration_ms = duration_ms - COALESCE(OLD.duration_ms, 0),
				timed_events = timed_events - CASE WHEN COALESCE(OLD.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				cost_usd = cost_usd - COALESCE(OLD.cost_usd, 0)
			WHERE hour_bucket = strftime('%Y-%m-%d %H', OLD.log_timestamp)
				AND device_id = COALESCE(OLD.device_id, 'local')
				AND source = OLD.source;
			DELETE FROM usage_hourly_totals
			WHERE hour_bucket = strftime('%Y-%m-%d %H', OLD.log_timestamp)
				AND device_id = COALESCE(OLD.device_id, 'local')
				AND source = OLD.source
				AND events <= 0;
		END`,
		`CREATE TRIGGER IF NOT EXISTS trg_usage_hourly_totals_update_add
		AFTER UPDATE ON usage_records
		WHEN COALESCE(NEW.superseded, 0) = 0
			AND strftime('%Y-%m-%d %H', NEW.log_timestamp) IS NOT NULL
			AND (
				COALESCE(OLD.superseded, 0) != 0
				OR strftime('%Y-%m-%d %H', OLD.log_timestamp) IS NOT strftime('%Y-%m-%d %H', NEW.log_timestamp)
				OR COALESCE(OLD.device_id, 'local') IS NOT COALESCE(NEW.device_id, 'local')
				OR OLD.source IS NOT NEW.source
				OR COALESCE(OLD.input_tokens, 0) IS NOT COALESCE(NEW.input_tokens, 0)
				OR COALESCE(OLD.cached_tokens, 0) IS NOT COALESCE(NEW.cached_tokens, 0)
				OR COALESCE(OLD.cache_creation_tokens, 0) IS NOT COALESCE(NEW.cache_creation_tokens, 0)
				OR COALESCE(OLD.output_tokens, 0) IS NOT COALESCE(NEW.output_tokens, 0)
				OR COALESCE(OLD.timed_output_tokens, 0) IS NOT COALESCE(NEW.timed_output_tokens, 0)
				OR COALESCE(OLD.duration_ms, 0) IS NOT COALESCE(NEW.duration_ms, 0)
				OR COALESCE(OLD.cost_usd, 0) IS NOT COALESCE(NEW.cost_usd, 0)
			)
		BEGIN
			INSERT INTO usage_hourly_totals (
				hour_bucket, device_id, source, events, input_tokens, cached_tokens,
				cache_creation_tokens, output_tokens,
				timed_output_tokens, duration_ms, timed_events, cost_usd
			)
			VALUES (
				strftime('%Y-%m-%d %H', NEW.log_timestamp),
				COALESCE(NEW.device_id, 'local'), NEW.source, 1,
				COALESCE(NEW.input_tokens, 0), COALESCE(NEW.cached_tokens, 0),
				COALESCE(NEW.cache_creation_tokens, 0), COALESCE(NEW.output_tokens, 0),
				COALESCE(NEW.timed_output_tokens, 0), COALESCE(NEW.duration_ms, 0),
				CASE WHEN COALESCE(NEW.duration_ms, 0) > 0 THEN 1 ELSE 0 END,
				COALESCE(NEW.cost_usd, 0)
			)
			ON CONFLICT(hour_bucket, device_id, source) DO UPDATE SET
				events = usage_hourly_totals.events + excluded.events,
				input_tokens = usage_hourly_totals.input_tokens + excluded.input_tokens,
				cached_tokens = usage_hourly_totals.cached_tokens + excluded.cached_tokens,
				cache_creation_tokens = usage_hourly_totals.cache_creation_tokens + excluded.cache_creation_tokens,
				output_tokens = usage_hourly_totals.output_tokens + excluded.output_tokens,
				timed_output_tokens = usage_hourly_totals.timed_output_tokens + excluded.timed_output_tokens,
				duration_ms = usage_hourly_totals.duration_ms + excluded.duration_ms,
				timed_events = usage_hourly_totals.timed_events + excluded.timed_events,
				cost_usd = usage_hourly_totals.cost_usd + excluded.cost_usd;
		END`,
	} {
		if err := execMigration(conn, stmt, false); err != nil {
			return err
		}
	}
	return nil
}

// RebuildSourceTotalsSummary rebuilds the materialized all-time and hourly
// source totals from usage_records. The raw usage table remains the source of truth.
func (d *DB) RebuildSourceTotalsSummary() error {
	if err := rebuildSourceTotalsSummary(d.conn); err != nil {
		return err
	}
	return rebuildHourlyTotalsSummary(d.conn)
}

func rebuildSourceTotalsSummary(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM usage_source_totals"); err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO usage_source_totals (
			device_id, source, events, input_tokens, cached_tokens,
			cache_creation_tokens, output_tokens,
			timed_output_tokens, duration_ms, timed_events, cost_usd
		)
		SELECT
			COALESCE(device_id, 'local'), source, COUNT(*),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(timed_output_tokens), 0),
			COALESCE(SUM(duration_ms), 0),
			COALESCE(SUM(CASE WHEN COALESCE(duration_ms, 0) > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM usage_records
		WHERE ` + activeUsagePredicate + `
		GROUP BY COALESCE(device_id, 'local'), source
	`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func rebuildHourlyTotalsSummary(conn *sql.DB) error {
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM usage_hourly_totals"); err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO usage_hourly_totals (
			hour_bucket, device_id, source, events, input_tokens, cached_tokens,
			cache_creation_tokens, output_tokens,
			timed_output_tokens, duration_ms, timed_events, cost_usd
		)
		SELECT
			strftime('%Y-%m-%d %H', log_timestamp),
			COALESCE(device_id, 'local'), source, COUNT(*),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(timed_output_tokens), 0),
			COALESCE(SUM(duration_ms), 0),
			COALESCE(SUM(CASE WHEN COALESCE(duration_ms, 0) > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND strftime('%Y-%m-%d %H', log_timestamp) IS NOT NULL
		GROUP BY strftime('%Y-%m-%d %H', log_timestamp), COALESCE(device_id, 'local'), source
	`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// QuerySourceTotalsSince returns per-source aggregate stats without model/project details.
func (d *DB) QuerySourceTotalsSince(since time.Time, deviceID string, source string) ([]SourceTotalStat, error) {
	if since.IsZero() {
		return d.QuerySourceTotalsSummary(deviceID, source)
	}

	sinceUTC := since.UTC()
	hourFloor := sinceUTC.Truncate(time.Hour)
	hasPartial := !sinceUTC.Equal(hourFloor)
	fullStart := hourFloor
	if hasPartial {
		fullStart = hourFloor.Add(time.Hour)
	}

	bySource := make(map[string]SourceTotalStat, 8)

	// 1. Full hours from usage_hourly_totals.
	hourlyQuery := `
		SELECT source, COALESCE(SUM(events), 0),
			COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM usage_hourly_totals
		WHERE hour_bucket >= ?
	`
	hourlyArgs := []interface{}{formatHourBucket(fullStart)}
	if deviceID != "" && deviceID != "all" {
		hourlyQuery += " AND device_id = ?"
		hourlyArgs = append(hourlyArgs, deviceID)
	}
	if source != "" {
		hourlyQuery += " AND source = ?"
		hourlyArgs = append(hourlyArgs, source)
	}
	hourlyQuery += " GROUP BY source"

	rows, err := d.readConn.Query(hourlyQuery, hourlyArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s SourceTotalStat
		if err := rows.Scan(&s.Source, &s.Events,
			&s.InputTokens, &s.CachedTokens, &s.CacheCreationTokens, &s.OutputTokens, &s.TotalCost); err != nil {
			rows.Close()
			return nil, err
		}
		bySource[s.Source] = s
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	// 2. Partial boundary hour [since, fullStart) from usage_records via range index.
	if hasPartial {
		partialQuery := `
			SELECT source, COUNT(*),
				COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0),
				COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0),
				COALESCE(SUM(cost_usd), 0)
			FROM usage_records
			WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)
		`
		partialArgs := []interface{}{formatLogTimestamp(sinceUTC), formatLogTimestamp(fullStart)}
		if deviceID != "" && deviceID != "all" {
			partialQuery += " AND device_id = ?"
			partialArgs = append(partialArgs, deviceID)
		}
		if source != "" {
			partialQuery += " AND source = ?"
			partialArgs = append(partialArgs, source)
		}
		partialQuery += " GROUP BY source"

		pRows, err := d.readConn.Query(partialQuery, partialArgs...)
		if err != nil {
			return nil, err
		}
		for pRows.Next() {
			var s SourceTotalStat
			if err := pRows.Scan(&s.Source, &s.Events,
				&s.InputTokens, &s.CachedTokens, &s.CacheCreationTokens, &s.OutputTokens, &s.TotalCost); err != nil {
				pRows.Close()
				return nil, err
			}
			cur := bySource[s.Source]
			cur.Source = s.Source
			cur.Events += s.Events
			cur.InputTokens += s.InputTokens
			cur.CachedTokens += s.CachedTokens
			cur.CacheCreationTokens += s.CacheCreationTokens
			cur.OutputTokens += s.OutputTokens
			cur.TotalCost += s.TotalCost
			bySource[s.Source] = cur
		}
		if err := pRows.Err(); err != nil {
			pRows.Close()
			return nil, err
		}
		if err := pRows.Close(); err != nil {
			return nil, err
		}
	}

	stats := make([]SourceTotalStat, 0, len(bySource))
	for _, s := range bySource {
		stats = append(stats, s)
	}
	slices.SortFunc(stats, func(a, b SourceTotalStat) int {
		if c := cmp.Compare(b.TotalCost, a.TotalCost); c != 0 {
			return c
		}
		return cmp.Compare(a.Source, b.Source)
	})
	return stats, nil
}

// QuerySourceTotalsSummary returns all-time per-source totals from the maintained summary table.
func (d *DB) QuerySourceTotalsSummary(deviceID string, source string) ([]SourceTotalStat, error) {
	query := `
		SELECT source, COALESCE(SUM(events), 0) as events,
			COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM usage_source_totals
		WHERE 1 = 1
	`
	var args []interface{}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	query += `
		GROUP BY source
		ORDER BY SUM(cost_usd) DESC
	`

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := make([]SourceTotalStat, 0, 8)
	for rows.Next() {
		var s SourceTotalStat
		if err := rows.Scan(&s.Source, &s.Events,
			&s.InputTokens, &s.CachedTokens, &s.CacheCreationTokens, &s.OutputTokens, &s.TotalCost); err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}
	return stats, rows.Err()
}
