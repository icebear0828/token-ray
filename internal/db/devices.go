package db

import (
	"ai-flight-dashboard/internal/model"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// QueryDevices returns a list of unique active devices.
func (d *DB) QueryDevices() ([]string, error) {
	rows, err := d.readConn.Query("SELECT DISTINCT device_id FROM usage_source_totals ORDER BY device_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	devices := make([]string, 0, 8)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		devices = append(devices, id)
	}
	return devices, rows.Err()
}

// QueryDeviceSummaries returns active device aggregates plus manual aliases,
// merging first_seen/last_seen seamlessly across hot usage_records and cold usage_hourly_rollups.
func (d *DB) QueryDeviceSummaries() ([]model.DeviceSummary, error) {
	query := `
		WITH device_ids AS (
			SELECT DISTINCT device_id FROM usage_source_totals
			UNION
			SELECT device_id FROM device_aliases
		),
		agg AS (
			SELECT device_id,
				SUM(events) AS events,
				COALESCE(SUM(input_tokens), 0) AS input_tokens,
				COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
				COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
				COALESCE(SUM(output_tokens), 0) AS output_tokens,
				COALESCE(SUM(cost_usd), 0) AS total_cost
			FROM usage_source_totals
			GROUP BY device_id
		),
		hot_first AS (
			SELECT device_id, log_timestamp AS first_seen, MIN(julianday(log_timestamp))
			FROM usage_records
			WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) IS NOT NULL
			GROUP BY device_id
		),
		hot_last AS (
			SELECT device_id, log_timestamp AS last_seen, MAX(julianday(log_timestamp))
			FROM usage_records
			WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) IS NOT NULL
			GROUP BY device_id
		)
		SELECT device_ids.device_id,
			COALESCE(device_aliases.display_name, device_ids.device_id) AS display_name,
			COALESCE(agg.events, 0),
			COALESCE(agg.input_tokens, 0),
			COALESCE(agg.cached_tokens, 0),
			COALESCE(agg.cache_creation_tokens, 0),
			COALESCE(agg.output_tokens, 0),
			COALESCE(agg.total_cost, 0),
			hot_first.first_seen,
			hot_last.last_seen,
			(
				SELECT MIN(hour_bucket) FROM usage_hourly_rollups
				WHERE ` + activeUsagePredicate + ` AND device_id = device_ids.device_id
			) AS min_hour,
			(
				SELECT MAX(hour_bucket) FROM usage_hourly_rollups
				WHERE ` + activeUsagePredicate + ` AND device_id = device_ids.device_id
			) AS max_hour
		FROM device_ids
		LEFT JOIN agg ON agg.device_id = device_ids.device_id
		LEFT JOIN hot_first ON hot_first.device_id = device_ids.device_id
		LEFT JOIN hot_last ON hot_last.device_id = device_ids.device_id
		LEFT JOIN device_aliases ON device_aliases.device_id = device_ids.device_id
		ORDER BY COALESCE(agg.total_cost, 0) DESC, device_ids.device_id
	`
	rows, err := d.readConn.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	devices := make([]model.DeviceSummary, 0, 8)
	for rows.Next() {
		var summary model.DeviceSummary
		var hotFirst, hotLast, coldFirst, coldLast sql.NullString
		if err := rows.Scan(
			&summary.ID,
			&summary.DisplayName,
			&summary.Events,
			&summary.InputTokens,
			&summary.CachedTokens,
			&summary.CacheCreationTokens,
			&summary.OutputTokens,
			&summary.TotalCost,
			&hotFirst,
			&hotLast,
			&coldFirst,
			&coldLast,
		); err != nil {
			return nil, err
		}
		if hotFirst.Valid {
			if ts, err := parseLogTimestamp(hotFirst.String); err == nil {
				summary.FirstSeen = ts
			}
		}
		if coldFirst.Valid {
			if ts, err := parseLogTimestamp(coldFirst.String); err == nil {
				if summary.FirstSeen.IsZero() || ts.Before(summary.FirstSeen) {
					summary.FirstSeen = ts
				}
			}
		}
		if hotLast.Valid {
			if ts, err := parseLogTimestamp(hotLast.String); err == nil {
				summary.LastSeen = ts
			}
		}
		if coldLast.Valid {
			if ts, err := parseLogTimestamp(coldLast.String); err == nil {
				if summary.LastSeen.IsZero() || ts.After(summary.LastSeen) {
					summary.LastSeen = ts
				}
			}
		}
		devices = append(devices, summary)
	}
	return devices, rows.Err()
}

// SupersedeDevice hides all active rows for a device ID across hot usage_records,
// cold usage_hourly_rollups, and usage_model_variants without deleting them.
func (d *DB) SupersedeDevice(deviceID string) (int64, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return 0, errors.New("device id is required")
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	nowTS := formatLogTimestamp(time.Now().UTC())
	hotResult, err := tx.Exec(
		"UPDATE usage_records SET superseded = 1, updated_at = ? WHERE device_id = ? AND "+activeUsagePredicate,
		nowTS, deviceID,
	)
	if err != nil {
		return 0, err
	}
	hotChanged, err := hotResult.RowsAffected()
	if err != nil {
		return 0, err
	}

	rollupResult, err := tx.Exec(
		"UPDATE usage_hourly_rollups SET superseded = 1, updated_at = ? WHERE device_id = ? AND "+activeUsagePredicate,
		nowTS, deviceID,
	)
	if err != nil {
		return 0, err
	}
	rollupChanged, err := rollupResult.RowsAffected()
	if err != nil {
		return 0, err
	}

	if _, err := tx.Exec(
		"UPDATE usage_model_variants SET superseded = 1, updated_at = ? WHERE device_id = ? AND "+activeUsagePredicate,
		nowTS, deviceID,
	); err != nil {
		return 0, err
	}

	if _, err := tx.Exec("DELETE FROM session_watermarks WHERE device_id = ?", deviceID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("DELETE FROM device_aliases WHERE device_id = ?", deviceID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return hotChanged + rollupChanged, nil
}

// SetDeviceAlias sets or updates the display name for a device ID.
func (d *DB) SetDeviceAlias(deviceID, displayName string) error {
	deviceID = strings.TrimSpace(deviceID)
	displayName = strings.TrimSpace(displayName)
	if deviceID == "" || displayName == "" {
		return errors.New("device id and display name are required")
	}
	query := `INSERT INTO device_aliases (device_id, display_name) VALUES (?, ?)
	ON CONFLICT(device_id) DO UPDATE SET display_name = excluded.display_name`
	_, err := d.conn.Exec(query, deviceID, displayName)
	return err
}

// DeleteDeviceAlias removes a display name override for a device ID.
func (d *DB) DeleteDeviceAlias(deviceID string) (int64, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return 0, errors.New("device id is required")
	}
	result, err := d.conn.Exec("DELETE FROM device_aliases WHERE device_id = ?", deviceID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// GetDeviceAliases returns a map of deviceID to displayName.
func (d *DB) GetDeviceAliases() (map[string]string, error) {
	rows, err := d.readConn.Query("SELECT device_id, display_name FROM device_aliases")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	aliases := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err == nil {
			aliases[id] = name
		}
	}
	return aliases, rows.Err()
}
