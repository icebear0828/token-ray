package db

import (
	"ai-flight-dashboard/internal/model"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

type UsageCostCalculator func(model string, inputTokens int, cachedTokens int, cacheCreationTokens int, outputTokens int) (float64, error)

// sqlExecer is the subset of *sql.DB and *sql.Tx used by usage writes, so the
// same statements can run either directly or inside a transaction.
type sqlExecer interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
	QueryRow(query string, args ...interface{}) *sql.Row
}

// InsertUsage inserts a usage record with current timestamp (for live watcher).
func (d *DB) InsertUsage(u model.TokenUsage, cost float64, deviceID string) error {
	ts := time.Now().UTC()
	if !u.Timestamp.IsZero() {
		ts = u.Timestamp
	}
	return d.InsertUsageWithTime(u, cost, ts, "", deviceID)
}

// InsertUsageWithTime inserts a usage record with an explicit log timestamp.
// If UUID is present, it will UPSERT (overwrite older states of the same generation).
// If UUID is empty, duplicate records are silently ignored.
func (d *DB) InsertUsageWithTime(u model.TokenUsage, cost float64, logTS time.Time, filePath string, deviceID string) error {
	return d.insertUsageWithTime(u, cost, logTS, filePath, deviceID, false)
}

func (d *DB) RecalculateUsageCosts(calculate UsageCostCalculator) (int64, error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	updatedAt := formatLogTimestamp(time.Now().UTC())
	var changed int64

	// 1. Recalculate hot usage_records.
	{
		rows, err := tx.Query(`
			SELECT id, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
			FROM usage_records
		`)
		if err != nil {
			return 0, err
		}

		type costUpdate struct {
			id   int64
			cost float64
		}
		var updates []costUpdate
		for rows.Next() {
			var id int64
			var modelName string
			var inputTokens, cachedTokens, cacheCreationTokens, outputTokens int
			var existingCost float64
			if err := rows.Scan(&id, &modelName, &inputTokens, &cachedTokens, &cacheCreationTokens, &outputTokens, &existingCost); err != nil {
				rows.Close()
				return 0, err
			}
			cost, err := calculate(modelName, inputTokens, cachedTokens, cacheCreationTokens, outputTokens)
			if err != nil {
				rows.Close()
				return 0, err
			}
			if math.Abs(existingCost-cost) <= 0.000000001 {
				continue
			}
			updates = append(updates, costUpdate{id: id, cost: cost})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}

		if len(updates) > 0 {
			stmt, err := tx.Prepare("UPDATE usage_records SET cost_usd = ?, updated_at = ? WHERE id = ?")
			if err != nil {
				return 0, err
			}
			for _, update := range updates {
				result, err := stmt.Exec(update.cost, updatedAt, update.id)
				if err != nil {
					stmt.Close()
					return changed, err
				}
				n, err := result.RowsAffected()
				if err != nil {
					stmt.Close()
					return changed, err
				}
				changed += n
			}
			stmt.Close()
		}
	}

	// 2. Recalculate cold usage_hourly_rollups.
	var rollupsChanged int64
	{
		rows, err := tx.Query(`
			SELECT rowid, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
			FROM usage_hourly_rollups
		`)
		if err != nil {
			return changed, err
		}
		type rollupCostUpdate struct {
			rowID int64
			cost  float64
		}
		var updates []rollupCostUpdate
		for rows.Next() {
			var rowID int64
			var modelName string
			var inputTokens, cachedTokens, cacheCreationTokens, outputTokens int
			var existingCost float64
			if err := rows.Scan(&rowID, &modelName, &inputTokens, &cachedTokens, &cacheCreationTokens, &outputTokens, &existingCost); err != nil {
				rows.Close()
				return changed, err
			}
			cost, err := calculate(modelName, inputTokens, cachedTokens, cacheCreationTokens, outputTokens)
			if err != nil {
				rows.Close()
				return changed, err
			}
			if math.Abs(existingCost-cost) <= 0.000000001 {
				continue
			}
			updates = append(updates, rollupCostUpdate{rowID: rowID, cost: cost})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return changed, err
		}
		if err := rows.Close(); err != nil {
			return changed, err
		}

		if len(updates) > 0 {
			stmt, err := tx.Prepare("UPDATE usage_hourly_rollups SET cost_usd = ?, updated_at = ? WHERE rowid = ?")
			if err != nil {
				return changed, err
			}
			for _, u := range updates {
				result, err := stmt.Exec(u.cost, updatedAt, u.rowID)
				if err != nil {
					stmt.Close()
					return changed, err
				}
				n, err := result.RowsAffected()
				if err != nil {
					stmt.Close()
					return changed, err
				}
				rollupsChanged += n
				changed += n
			}
			stmt.Close()
		}
	}

	// 3. Recalculate cold usage_model_variants (priced by canonical model).
	{
		rows, err := tx.Query(`
			SELECT rowid, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
			FROM usage_model_variants
		`)
		if err != nil {
			return changed, err
		}
		type variantCostUpdate struct {
			rowID int64
			cost  float64
		}
		var updates []variantCostUpdate
		for rows.Next() {
			var rowID int64
			var modelName string
			var inputTokens, cachedTokens, cacheCreationTokens, outputTokens int
			var existingCost float64
			if err := rows.Scan(&rowID, &modelName, &inputTokens, &cachedTokens, &cacheCreationTokens, &outputTokens, &existingCost); err != nil {
				rows.Close()
				return changed, err
			}
			cost, err := calculate(modelName, inputTokens, cachedTokens, cacheCreationTokens, outputTokens)
			if err != nil {
				rows.Close()
				return changed, err
			}
			if math.Abs(existingCost-cost) <= 0.000000001 {
				continue
			}
			updates = append(updates, variantCostUpdate{rowID: rowID, cost: cost})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return changed, err
		}
		if err := rows.Close(); err != nil {
			return changed, err
		}

		if len(updates) > 0 {
			stmt, err := tx.Prepare("UPDATE usage_model_variants SET cost_usd = ?, updated_at = ? WHERE rowid = ?")
			if err != nil {
				return changed, err
			}
			for _, u := range updates {
				if _, err := stmt.Exec(u.cost, updatedAt, u.rowID); err != nil {
					stmt.Close()
					return changed, err
				}
			}
			stmt.Close()
		}
	}

	// 4. Recalculate session_watermarks so future resumed sessions compute delta cost at updated prices.
	{
		rows, err := tx.Query(`
			SELECT rowid, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
			FROM session_watermarks
		`)
		if err != nil {
			return changed, err
		}
		type wmCostUpdate struct {
			rowID int64
			cost  float64
		}
		var updates []wmCostUpdate
		for rows.Next() {
			var rowID int64
			var modelName string
			var inputTokens, cachedTokens, cacheCreationTokens, outputTokens int
			var existingCost float64
			if err := rows.Scan(&rowID, &modelName, &inputTokens, &cachedTokens, &cacheCreationTokens, &outputTokens, &existingCost); err != nil {
				rows.Close()
				return changed, err
			}
			cost, err := calculate(modelName, inputTokens, cachedTokens, cacheCreationTokens, outputTokens)
			if err != nil {
				rows.Close()
				return changed, err
			}
			if math.Abs(existingCost-cost) <= 0.000000001 {
				continue
			}
			updates = append(updates, wmCostUpdate{rowID: rowID, cost: cost})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return changed, err
		}
		if err := rows.Close(); err != nil {
			return changed, err
		}

		if len(updates) > 0 {
			stmt, err := tx.Prepare("UPDATE session_watermarks SET cost_usd = ? WHERE rowid = ?")
			if err != nil {
				return changed, err
			}
			for _, u := range updates {
				if _, err := stmt.Exec(u.cost, u.rowID); err != nil {
					stmt.Close()
					return changed, err
				}
			}
			stmt.Close()
		}
	}

	// Eliminate any trigger float drift when bulk cold rollups were recalculated.
	if rollupsChanged > 0 {
		if err := rebuildSourceTotalsSummaryExec(tx); err != nil {
			return changed, err
		}
		if err := rebuildHourlyTotalsSummaryExec(tx); err != nil {
			return changed, err
		}
	}

	if err := tx.Commit(); err != nil {
		return changed, err
	}
	return changed, nil
}

func (d *DB) insertUsageWithTime(u model.TokenUsage, cost float64, logTS time.Time, filePath string, deviceID string, superseded bool) error {
	return insertUsageWithTimeExec(d.conn, u, cost, logTS, filePath, deviceID, superseded)
}

func (d *DB) insertUsageWithTimeUpdatedAt(u model.TokenUsage, cost float64, logTS time.Time, filePath string, deviceID string, updatedAtTS time.Time, superseded bool) error {
	return insertUsageWithTimeUpdatedAtExec(d.conn, u, cost, logTS, filePath, deviceID, updatedAtTS, superseded, false)
}

func insertUsageWithTimeExec(e sqlExecer, u model.TokenUsage, cost float64, logTS time.Time, filePath string, deviceID string, superseded bool) error {
	return insertUsageWithTimeUpdatedAtExec(e, u, cost, logTS, filePath, deviceID, time.Now().UTC(), superseded, true)
}

func applySessionWatermarkExec(e sqlExecer, u model.TokenUsage, cost float64, deviceID string) (model.TokenUsage, float64, bool, error) {
	baseUUID := baseCumulativeSessionUUID(u.UUID)
	var wIn, wCached, wCC, wOut, wTimedOut, gen int
	var wDur int64
	var wCost float64
	err := e.QueryRow(`
		SELECT input_tokens, cached_tokens, cache_creation_tokens, output_tokens,
			duration_ms, timed_output_tokens, cost_usd, generation
		FROM session_watermarks
		WHERE device_id = ? AND uuid = ?
	`, deviceID, baseUUID).Scan(&wIn, &wCached, &wCC, &wOut, &wDur, &wTimedOut, &wCost, &gen)
	if errors.Is(err, sql.ErrNoRows) {
		return u, cost, false, nil
	}
	if err != nil {
		return u, cost, false, err
	}

	deltaIn := u.InputTokens - wIn
	if deltaIn < 0 {
		deltaIn = 0
	}
	deltaCached := u.CachedTokens - wCached
	if deltaCached < 0 {
		deltaCached = 0
	}
	deltaCC := u.CacheCreationTokens - wCC
	if deltaCC < 0 {
		deltaCC = 0
	}
	deltaOut := u.OutputTokens - wOut
	if deltaOut < 0 {
		deltaOut = 0
	}
	deltaDur := u.DurationMS - wDur
	if deltaDur < 0 {
		deltaDur = 0
	}
	deltaTimedOut := u.TimedOutputTokens - wTimedOut
	if deltaTimedOut < 0 {
		deltaTimedOut = 0
	}
	deltaCost := cost - wCost
	if deltaCost < 0 {
		deltaCost = 0
	}

	if deltaIn == 0 && deltaCached == 0 && deltaCC == 0 && deltaOut == 0 && deltaDur == 0 && deltaCost <= 1e-12 {
		return u, cost, true, nil
	}

	u.InputTokens = deltaIn
	u.CachedTokens = deltaCached
	u.CacheCreationTokens = deltaCC
	u.OutputTokens = deltaOut
	u.DurationMS = deltaDur
	u.TimedOutputTokens = deltaTimedOut
	u.UUID = fmt.Sprintf("%s%s%d", baseUUID, sessionEpochMarker, gen)
	return u, deltaCost, false, nil
}

func insertUsageWithTimeUpdatedAtExec(e sqlExecer, u model.TokenUsage, cost float64, logTS time.Time, filePath string, deviceID string, updatedAtTS time.Time, superseded bool, applyWatermark bool) error {
	if updatedAtTS.IsZero() {
		updatedAtTS = time.Now().UTC()
	}
	if applyWatermark && !superseded && isCumulativeSessionUUID(u.UUID) {
		adjusted, adjustedCost, skip, err := applySessionWatermarkExec(e, u, cost, deviceID)
		if err != nil {
			return err
		}
		if skip {
			return nil
		}
		u = adjusted
		cost = adjustedCost
	}
	durationMS, timedOutputTokens := normalizeTiming(u)
	logTimestamp := formatLogTimestamp(logTS)
	updatedAt := formatLogTimestamp(updatedAtTS)
	supersededValue := 0
	if superseded {
		supersededValue = 1
	}
	if u.UUID != "" {
		query := `
		INSERT INTO usage_records (uuid, log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, duration_ms, timed_output_tokens, cost_usd, file_path, device_id, superseded)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(device_id, uuid) WHERE uuid IS NOT NULL AND uuid != '' DO UPDATE SET
			source = excluded.source,
			model = excluded.model,
			raw_model = CASE WHEN excluded.raw_model != '' THEN excluded.raw_model ELSE usage_records.raw_model END,
			model_enum = CASE WHEN excluded.model_enum != '' THEN excluded.model_enum ELSE usage_records.model_enum END,
			log_timestamp = excluded.log_timestamp,
			updated_at = excluded.updated_at,
			project = excluded.project,
			input_tokens = excluded.input_tokens,
			cached_tokens = excluded.cached_tokens,
			cache_creation_tokens = excluded.cache_creation_tokens,
			output_tokens = excluded.output_tokens,
			duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE usage_records.duration_ms END,
			timed_output_tokens = CASE WHEN excluded.duration_ms > 0 THEN excluded.timed_output_tokens ELSE usage_records.timed_output_tokens END,
			cost_usd = excluded.cost_usd,
			file_path = CASE
				WHEN excluded.file_path != '' THEN excluded.file_path
				ELSE usage_records.file_path
			END,
			device_id = excluded.device_id,
			superseded = excluded.superseded
		WHERE julianday(excluded.updated_at) >= julianday(COALESCE(usage_records.updated_at, usage_records.timestamp, usage_records.log_timestamp))
		`
		_, err := e.Exec(query, u.UUID, logTimestamp, updatedAt, u.Source, u.Model, u.RawModel, u.ModelEnum, u.Project, u.InputTokens, u.CachedTokens, u.CacheCreationTokens, u.OutputTokens, durationMS, timedOutputTokens, cost, filePath, deviceID, supersededValue)
		return err
	}

	if !superseded {
		newerSuperseded, err := hasNewerSupersededLegacyRecordExec(e, u, logTimestamp, filePath, deviceID, updatedAt)
		if err != nil {
			return err
		}
		if newerSuperseded {
			return nil
		}
	}

	query := `
	INSERT OR IGNORE INTO usage_records (log_timestamp, updated_at, source, model, raw_model, model_enum, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, duration_ms, timed_output_tokens, cost_usd, file_path, device_id, superseded)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	_, err := e.Exec(query, logTimestamp, updatedAt, u.Source, u.Model, u.RawModel, u.ModelEnum, u.Project, u.InputTokens, u.CachedTokens, u.CacheCreationTokens, u.OutputTokens, durationMS, timedOutputTokens, cost, filePath, deviceID, supersededValue)
	return err
}

func normalizeTiming(u model.TokenUsage) (int64, int) {
	if u.DurationMS <= 0 || u.TimedOutputTokens <= 0 {
		return 0, 0
	}
	timedOutput := u.TimedOutputTokens
	if timedOutput > u.OutputTokens {
		timedOutput = u.OutputTokens
	}
	if timedOutput <= 0 {
		return 0, 0
	}
	return u.DurationMS, timedOutput
}

func hasNewerSupersededLegacyRecordExec(e sqlExecer, u model.TokenUsage, logTimestamp string, filePath string, deviceID string, updatedAt string) (bool, error) {
	var exists int
	err := e.QueryRow(`
		SELECT 1
		FROM usage_records
		WHERE log_timestamp = ?
			AND source = ?
			AND model = ?
			AND input_tokens = ?
			AND cached_tokens = ?
			AND cache_creation_tokens = ?
			AND output_tokens = ?
			AND file_path = ?
			AND device_id = ?
			AND (uuid IS NULL OR uuid = '')
			AND COALESCE(superseded, 0) != 0
			AND julianday(COALESCE(updated_at, timestamp, log_timestamp)) >= julianday(?)
		LIMIT 1
	`, logTimestamp, u.Source, u.Model, u.InputTokens, u.CachedTokens, u.CacheCreationTokens, u.OutputTokens, filePath, deviceID, updatedAt).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return exists == 1, nil
}

// SupersedeLegacyUsageBySourceFilePathsAndDevices hides legacy no-UUID rows
// matching exact source, file path, and device IDs. Empty path/device lists are
// no-ops. Rows are retained for audit and recovery.
func (d *DB) SupersedeLegacyUsageBySourceFilePathsAndDevices(source string, filePaths []string, deviceIDs []string) (int64, error) {
	if source == "" || len(filePaths) == 0 || len(deviceIDs) == 0 {
		return 0, nil
	}

	seen := make(map[string]struct{})
	var changed int64
	for _, filePath := range filePaths {
		if filePath == "" {
			continue
		}
		for _, deviceID := range deviceIDs {
			key := filePath + "\x00" + deviceID
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			result, err := d.conn.Exec("UPDATE usage_records SET superseded = 1, updated_at = ? WHERE source = ? AND file_path = ? AND device_id = ? AND (uuid IS NULL OR uuid = '') AND COALESCE(superseded, 0) = 0", formatLogTimestamp(time.Now().UTC()), source, filePath, deviceID)
			if err != nil {
				return changed, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return changed, err
			}
			changed += n
		}
	}
	return changed, nil
}

func uuidPrefixUpperBound(prefix string) (string, bool) {
	if prefix == "" {
		return "", false
	}
	b := []byte(prefix)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xFF {
			b[i]++
			return string(b[:i+1]), true
		}
	}
	return "", false
}

func buildSupersedeUUIDPrefixSQL(updatedAt, source, filePath, deviceID, uuidPrefix string) (string, []interface{}) {
	if upper, ok := uuidPrefixUpperBound(uuidPrefix); ok {
		return `UPDATE usage_records
			SET superseded = 1, updated_at = ?
			WHERE device_id = ?
				AND uuid IS NOT NULL AND uuid != ''
				AND uuid >= ? AND uuid < ?
				AND source = ?
				AND file_path = ?
				AND COALESCE(superseded, 0) = 0`,
			[]interface{}{updatedAt, deviceID, uuidPrefix, upper, source, filePath}
	}
	return `UPDATE usage_records
		SET superseded = 1, updated_at = ?
		WHERE device_id = ?
			AND uuid IS NOT NULL AND uuid != ''
			AND uuid LIKE ?
			AND source = ?
			AND file_path = ?
			AND COALESCE(superseded, 0) = 0`,
		[]interface{}{updatedAt, deviceID, uuidPrefix + "%", source, filePath}
}

func supersedeUsageBySourceFilePathDeviceUUIDPrefixExec(e sqlExecer, source, filePath, deviceID, uuidPrefix string) (int64, error) {
	if source == "" || filePath == "" || deviceID == "" || uuidPrefix == "" {
		return 0, nil
	}
	query, args := buildSupersedeUUIDPrefixSQL(formatLogTimestamp(time.Now().UTC()), source, filePath, deviceID, uuidPrefix)
	result, err := e.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// SupersedeUsageBySourceFilePathDeviceUUIDPrefix hides active rows from a
// superseded source that used different UUIDs for the same underlying usage.
func (d *DB) SupersedeUsageBySourceFilePathDeviceUUIDPrefix(source string, filePath string, deviceID string, uuidPrefix string) (int64, error) {
	return supersedeUsageBySourceFilePathDeviceUUIDPrefixExec(d.conn, source, filePath, deviceID, uuidPrefix)
}

// DeduplicateExisting removes duplicate usage records, keeping the one with the lowest rowid.
// Returns the number of rows removed.
func (d *DB) DeduplicateExisting() (int64, error) {
	query := `
	DELETE FROM usage_records WHERE id NOT IN (
		SELECT MIN(id) FROM usage_records
		WHERE COALESCE(superseded, 0) = 0
		GROUP BY log_timestamp, file_path, model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, device_id
	) AND (uuid IS NULL OR uuid = '') AND COALESCE(superseded, 0) = 0`
	result, err := d.conn.Exec(query)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// RawExec executes a raw SQL statement. Exposed for testing only.
func (d *DB) RawExec(query string, args ...interface{}) error {
	_, err := d.conn.Exec(query, args...)
	if err == nil {
		d.invalidateOffsetCache()
	}
	return err
}
