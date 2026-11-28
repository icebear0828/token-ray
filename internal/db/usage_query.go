package db

import (
	"ai-flight-dashboard/internal/model"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"
)

type periodGroupAgg struct {
	cost          float64
	input         int
	cached        int
	cacheCreation int
	output        int
	timedOutput   int
	duration      int64
	timedEvents   int
}

func (g *periodGroupAgg) add(other periodGroupAgg) {
	g.cost += other.cost
	g.input += other.input
	g.cached += other.cached
	g.cacheCreation += other.cacheCreation
	g.output += other.output
	g.timedOutput += other.timedOutput
	g.duration += other.duration
	g.timedEvents += other.timedEvents
}

// QueryPeriodStatsSince returns total cost and token breakdown since the given time.
// source filters by source column (e.g. "Claude Code", "Gemini CLI"); empty means all.
func (d *DB) QueryPeriodStatsSince(since time.Time, deviceID string, source string) (float64, int, int, int, int, error) {
	var cost sql.NullFloat64
	var inTok, cacheTok, cacheCreationTok, outTok sql.NullInt64
	query := "SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0) FROM usage_records WHERE " + activeUsagePredicate + " AND julianday(log_timestamp) >= julianday(?)"
	args := []interface{}{formatLogTimestamp(since)}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	err := d.readConn.QueryRow(query, args...).Scan(&cost, &inTok, &cacheTok, &cacheCreationTok, &outTok)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	return cost.Float64, int(inTok.Int64), int(cacheTok.Int64), int(cacheCreationTok.Int64), int(outTok.Int64), nil
}

func (d *DB) queryAllTimePeriodAgg(deviceID string, source string) (periodGroupAgg, error) {
	query := `SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0),
		COALESCE(SUM(output_tokens), 0), COALESCE(SUM(timed_output_tokens), 0),
		COALESCE(SUM(duration_ms), 0), COALESCE(SUM(timed_events), 0)
		FROM usage_source_totals WHERE 1 = 1`
	var args []interface{}
	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}
	var g periodGroupAgg
	err := d.readConn.QueryRow(query, args...).Scan(
		&g.cost, &g.input, &g.cached, &g.cacheCreation,
		&g.output, &g.timedOutput, &g.duration, &g.timedEvents,
	)
	return g, err
}

func (d *DB) queryPartialHourPeriodAgg(startInclusive time.Time, endExclusive time.Time, deviceID string, source string) (periodGroupAgg, error) {
	query := `SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0),
		COALESCE(SUM(output_tokens), 0), COALESCE(SUM(timed_output_tokens), 0),
		COALESCE(SUM(duration_ms), 0), COALESCE(SUM(CASE WHEN COALESCE(duration_ms, 0) > 0 THEN 1 ELSE 0 END), 0)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}
	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}
	var g periodGroupAgg
	err := d.readConn.QueryRow(query, args...).Scan(
		&g.cost, &g.input, &g.cached, &g.cacheCreation,
		&g.output, &g.timedOutput, &g.duration, &g.timedEvents,
	)
	return g, err
}

// QueryPeriodStatsBuckets returns multiple period aggregates in a fast rollup
// pass over usage_source_totals (for ALL) and usage_hourly_totals plus at most
// one indexed partial-hour slice per non-hour-aligned window boundary.
// A zero Since value means the all-time bucket.
func (d *DB) QueryPeriodStatsBuckets(windows []PeriodStatsWindow, deviceID string, source string) ([]PeriodStatsBucket, error) {
	if len(windows) == 0 {
		return []PeriodStatsBucket{}, nil
	}

	type condBound struct {
		since      time.Time
		ts         string
		fullStart  time.Time
		fullBucket string
		hasPartial bool
		fullIdx    int
	}
	hasAll := false
	uniqueBounds := make([]condBound, 0, len(windows))
	for _, window := range windows {
		if window.Since.IsZero() {
			hasAll = true
			continue
		}
		sinceUTC := window.Since.UTC()
		ts := formatLogTimestamp(sinceUTC)
		seen := false
		for _, b := range uniqueBounds {
			if b.ts == ts {
				seen = true
				break
			}
		}
		if !seen {
			hourFloor := sinceUTC.Truncate(time.Hour)
			hasPartial := !sinceUTC.Equal(hourFloor)
			fullStart := hourFloor
			if hasPartial {
				fullStart = hourFloor.Add(time.Hour)
			}
			uniqueBounds = append(uniqueBounds, condBound{
				since:      sinceUTC,
				ts:         ts,
				fullStart:  fullStart,
				fullBucket: formatHourBucket(fullStart),
				hasPartial: hasPartial,
			})
		}
	}
	slices.SortFunc(uniqueBounds, func(a, b condBound) int {
		// Newest (largest Since) first.
		return b.since.Compare(a.since)
	})

	windowBoundIdx := make([]int, len(windows))
	for i, window := range windows {
		if window.Since.IsZero() {
			windowBoundIdx[i] = -1
			continue
		}
		ts := formatLogTimestamp(window.Since)
		for j, b := range uniqueBounds {
			if b.ts == ts {
				windowBoundIdx[i] = j
				break
			}
		}
	}

	var allAgg periodGroupAgg
	if hasAll {
		var err error
		allAgg, err = d.queryAllTimePeriodAgg(deviceID, source)
		if err != nil {
			return nil, err
		}
	}

	boundAggs := make([]periodGroupAgg, len(uniqueBounds))
	if len(uniqueBounds) > 0 {
		// Deduplicate full-hour boundary strings (sorted newest-first) so one pass
		// over usage_hourly_totals computes all full-hour buckets via prefix sums.
		uniqueFullBuckets := make([]string, 0, len(uniqueBounds))
		for i := range uniqueBounds {
			fb := uniqueBounds[i].fullBucket
			idx := -1
			for j, existing := range uniqueFullBuckets {
				if existing == fb {
					idx = j
					break
				}
			}
			if idx < 0 {
				idx = len(uniqueFullBuckets)
				uniqueFullBuckets = append(uniqueFullBuckets, fb)
			}
			uniqueBounds[i].fullIdx = idx
		}

		// Ensure newest-first lexicographical order (YYYY-MM-DD HH).
		slices.SortFunc(uniqueFullBuckets, func(a, b string) int {
			return strings.Compare(b, a)
		})
		for i := range uniqueBounds {
			for j, fb := range uniqueFullBuckets {
				if uniqueBounds[i].fullBucket == fb {
					uniqueBounds[i].fullIdx = j
					break
				}
			}
		}

		fullGroups := make([]periodGroupAgg, len(uniqueFullBuckets))
		var query strings.Builder
		args := make([]interface{}, 0, len(uniqueFullBuckets)+3)
		query.WriteString("SELECT ")
		if len(uniqueFullBuckets) == 1 {
			query.WriteString("0 AS grp")
		} else {
			query.WriteString("CASE")
			for i := 0; i < len(uniqueFullBuckets)-1; i++ {
				query.WriteString(" WHEN hour_bucket >= ? THEN ")
				query.WriteString(strconv.Itoa(i))
				args = append(args, uniqueFullBuckets[i])
			}
			query.WriteString(" ELSE ")
			query.WriteString(strconv.Itoa(len(uniqueFullBuckets) - 1))
			query.WriteString(" END AS grp")
		}
		query.WriteString(`, COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(timed_output_tokens), 0), COALESCE(SUM(duration_ms), 0), COALESCE(SUM(timed_events), 0) FROM usage_hourly_totals WHERE hour_bucket >= ?`)
		args = append(args, uniqueFullBuckets[len(uniqueFullBuckets)-1])
		if deviceID != "" && deviceID != "all" {
			query.WriteString(" AND device_id = ?")
			args = append(args, deviceID)
		}
		if source != "" {
			query.WriteString(" AND source = ?")
			args = append(args, source)
		}
		if len(uniqueFullBuckets) > 1 {
			query.WriteString(" GROUP BY grp")
		}

		rows, err := d.readConn.Query(query.String(), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var grp int
			var g periodGroupAgg
			if err := rows.Scan(&grp, &g.cost, &g.input, &g.cached, &g.cacheCreation, &g.output, &g.timedOutput, &g.duration, &g.timedEvents); err != nil {
				rows.Close()
				return nil, err
			}
			if grp >= 0 && grp < len(fullGroups) {
				fullGroups[grp] = g
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}

		for i := 1; i < len(fullGroups); i++ {
			fullGroups[i].add(fullGroups[i-1])
		}

		for i, b := range uniqueBounds {
			boundAggs[i] = fullGroups[b.fullIdx]
			if b.hasPartial {
				partial, err := d.queryPartialHourPeriodAgg(b.since, b.fullStart, deviceID, source)
				if err != nil {
					return nil, err
				}
				boundAggs[i].add(partial)
			}
		}
	}

	buckets := make([]PeriodStatsBucket, 0, len(windows))
	for i, window := range windows {
		var g periodGroupAgg
		if windowBoundIdx[i] < 0 {
			g = allAgg
		} else {
			g = boundAggs[windowBoundIdx[i]]
		}
		buckets = append(buckets, PeriodStatsBucket{
			Label:               window.Label,
			Cost:                g.cost,
			InputTokens:         g.input,
			CachedTokens:        g.cached,
			CacheCreationTokens: g.cacheCreation,
			OutputTokens:        g.output,
			TimedOutputTokens:   g.timedOutput,
			DurationMS:          g.duration,
			TimedEvents:         g.timedEvents,
		})
	}
	return buckets, nil
}

// QueryPeriodStatsAll returns total cumulative cost and token breakdown.
// source filters by source column; empty means all.
func (d *DB) QueryPeriodStatsAll(deviceID string, source string) (float64, int, int, int, int, error) {
	g, err := d.queryAllTimePeriodAgg(deviceID, source)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	return g.cost, g.input, g.cached, g.cacheCreation, g.output, nil
}

// QueryTokenSourceSummaries returns per-source token totals using usage_source_totals
// for all-time totals and usage_hourly_totals plus at most one indexed partial hour
// for the recent window.
func (d *DB) QueryTokenSourceSummaries(since time.Time, deviceID string) ([]model.TokenSourceSummary, error) {
	totalQuery := `SELECT source,
		COALESCE(SUM(input_tokens + output_tokens), 0),
		COALESCE(SUM(cost_usd), 0)
		FROM usage_source_totals
		WHERE 1 = 1`
	var totalArgs []interface{}
	if deviceID != "" && deviceID != "all" {
		totalQuery += " AND device_id = ?"
		totalArgs = append(totalArgs, deviceID)
	}
	totalQuery += " GROUP BY source ORDER BY source"

	rows, err := d.readConn.Query(totalQuery, totalArgs...)
	if err != nil {
		return nil, err
	}
	summaries := make([]model.TokenSourceSummary, 0, 8)
	idxBySource := make(map[string]int, 8)
	for rows.Next() {
		var s model.TokenSourceSummary
		if err := rows.Scan(&s.Source, &s.TokensTotal, &s.CostTotal); err != nil {
			rows.Close()
			return nil, err
		}
		idxBySource[s.Source] = len(summaries)
		summaries = append(summaries, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(summaries) == 0 {
		return summaries, nil
	}

	sinceUTC := since.UTC()
	hourFloor := sinceUTC.Truncate(time.Hour)
	hasPartial := !sinceUTC.Equal(hourFloor)
	fullStart := hourFloor
	if hasPartial {
		fullStart = hourFloor.Add(time.Hour)
	}

	hourlyQuery := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM usage_hourly_totals
		WHERE hour_bucket >= ?`
	hourlyArgs := []interface{}{formatHourBucket(fullStart)}
	if deviceID != "" && deviceID != "all" {
		hourlyQuery += " AND device_id = ?"
		hourlyArgs = append(hourlyArgs, deviceID)
	}
	hourlyQuery += " GROUP BY source"

	hRows, err := d.readConn.Query(hourlyQuery, hourlyArgs...)
	if err != nil {
		return nil, err
	}
	for hRows.Next() {
		var src string
		var tokens int
		if err := hRows.Scan(&src, &tokens); err != nil {
			hRows.Close()
			return nil, err
		}
		if idx, ok := idxBySource[src]; ok {
			summaries[idx].Tokens24h += tokens
		}
	}
	if err := hRows.Err(); err != nil {
		hRows.Close()
		return nil, err
	}
	if err := hRows.Close(); err != nil {
		return nil, err
	}

	if hasPartial {
		partialQuery := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0)
			FROM usage_records
			WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
		partialArgs := []interface{}{formatLogTimestamp(sinceUTC), formatLogTimestamp(fullStart)}
		if deviceID != "" && deviceID != "all" {
			partialQuery += " AND device_id = ?"
			partialArgs = append(partialArgs, deviceID)
		}
		partialQuery += " GROUP BY source"

		pRows, err := d.readConn.Query(partialQuery, partialArgs...)
		if err != nil {
			return nil, err
		}
		for pRows.Next() {
			var src string
			var tokens int
			if err := pRows.Scan(&src, &tokens); err != nil {
				pRows.Close()
				return nil, err
			}
			if idx, ok := idxBySource[src]; ok {
				summaries[idx].Tokens24h += tokens
			}
		}
		if err := pRows.Err(); err != nil {
			pRows.Close()
			return nil, err
		}
		if err := pRows.Close(); err != nil {
			return nil, err
		}
	}

	return summaries, nil
}

// QueryDailyCostBuckets returns non-empty cost/token buckets in the given
// window, grouped at the requested granularity. A zero start means no lower
// bound (used by the all-time chart).
func (d *DB) QueryDailyCostBuckets(startInclusive time.Time, endExclusive time.Time, granularity string, deviceID string, source string) ([]model.DailyCostBucket, error) {
	if isHourAligned(endExclusive) && (startInclusive.IsZero() || isHourAligned(startInclusive)) {
		return d.queryDailyCostBucketsHourlyRollup(startInclusive, endExclusive, granularity, deviceID, source)
	}

	bucketExpr := bucketExpression(granularity)
	query := `SELECT ` + bucketExpr + `, COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(endExclusive)}

	if !startInclusive.IsZero() {
		query += ` AND julianday(log_timestamp) >= julianday(?)`
		args = append(args, formatLogTimestamp(startInclusive))
	}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	query += " GROUP BY " + bucketExpr + " ORDER BY " + bucketExpr

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := make([]model.DailyCostBucket, 0, 32)
	for rows.Next() {
		var bucket model.DailyCostBucket
		if err := rows.Scan(&bucket.Date, &bucket.Cost, &bucket.Tokens); err != nil {
			return nil, err
		}
		buckets = append(buckets, bucket)
	}
	return buckets, rows.Err()
}

func (d *DB) queryDailyCostBucketsHourlyRollup(startInclusive time.Time, endExclusive time.Time, granularity string, deviceID string, source string) ([]model.DailyCostBucket, error) {
	bucketExpr := hourlyRollupBucketExpression(granularity)
	query := `SELECT ` + bucketExpr + ` AS bucket, COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM usage_hourly_totals
		WHERE hour_bucket < ?`
	args := []interface{}{formatHourBucket(endExclusive)}

	if !startInclusive.IsZero() {
		query += ` AND hour_bucket >= ?`
		args = append(args, formatHourBucket(startInclusive))
	}
	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}
	query += " GROUP BY bucket ORDER BY bucket"

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := make([]model.DailyCostBucket, 0, 32)
	for rows.Next() {
		var bucket model.DailyCostBucket
		if err := rows.Scan(&bucket.Date, &bucket.Cost, &bucket.Tokens); err != nil {
			return nil, err
		}
		buckets = append(buckets, bucket)
	}
	return buckets, rows.Err()
}

func bucketExpression(granularity string) string {
	switch granularity {
	case BucketHourly:
		return "strftime('%Y-%m-%d %H:00', log_timestamp)"
	case BucketMonthly:
		return "strftime('%Y-%m', log_timestamp)"
	default:
		return "date(log_timestamp)"
	}
}

func hourlyRollupBucketExpression(granularity string) string {
	switch granularity {
	case BucketHourly:
		return "hour_bucket || ':00'"
	case BucketMonthly:
		return "substr(hour_bucket, 1, 7)"
	default:
		return "substr(hour_bucket, 1, 10)"
	}
}

// QueryCalendarHeatmapBuckets returns non-empty daily token buckets for a calendar heatmap.
func (d *DB) QueryCalendarHeatmapBuckets(startInclusive time.Time, endExclusive time.Time, deviceID string, source string) ([]model.CalendarHeatmapBucket, error) {
	if isHourAligned(startInclusive) && isHourAligned(endExclusive) {
		query := `SELECT substr(hour_bucket, 1, 10) AS d, COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(events), 0)
			FROM usage_hourly_totals
			WHERE hour_bucket >= ? AND hour_bucket < ?`
		args := []interface{}{formatHourBucket(startInclusive), formatHourBucket(endExclusive)}
		if deviceID != "" && deviceID != "all" {
			query += " AND device_id = ?"
			args = append(args, deviceID)
		}
		if source != "" {
			query += " AND source = ?"
			args = append(args, source)
		}
		query += " GROUP BY d ORDER BY d"

		rows, err := d.readConn.Query(query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		buckets := make([]model.CalendarHeatmapBucket, 0, 32)
		for rows.Next() {
			var bucket model.CalendarHeatmapBucket
			if err := rows.Scan(&bucket.Date, &bucket.Tokens, &bucket.Cost, &bucket.Events); err != nil {
				return nil, err
			}
			buckets = append(buckets, bucket)
		}
		return buckets, rows.Err()
	}

	query := `SELECT date(log_timestamp), COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_usd), 0), COUNT(*)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	query += " GROUP BY date(log_timestamp) ORDER BY date(log_timestamp)"

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := make([]model.CalendarHeatmapBucket, 0, 32)
	for rows.Next() {
		var bucket model.CalendarHeatmapBucket
		if err := rows.Scan(&bucket.Date, &bucket.Tokens, &bucket.Cost, &bucket.Events); err != nil {
			return nil, err
		}
		buckets = append(buckets, bucket)
	}
	return buckets, rows.Err()
}

// QueryToolShareBuckets returns token totals by source/tool in the given date window.
func (d *DB) QueryToolShareBuckets(startInclusive time.Time, endExclusive time.Time, deviceID string, source string) ([]model.ToolShareBucket, error) {
	if isHourAligned(startInclusive) && isHourAligned(endExclusive) {
		query := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(events), 0)
			FROM usage_hourly_totals
			WHERE hour_bucket >= ? AND hour_bucket < ?`
		args := []interface{}{formatHourBucket(startInclusive), formatHourBucket(endExclusive)}
		if deviceID != "" && deviceID != "all" {
			query += " AND device_id = ?"
			args = append(args, deviceID)
		}
		if source != "" {
			query += " AND source = ?"
			args = append(args, source)
		}
		query += " GROUP BY source ORDER BY COALESCE(SUM(input_tokens + output_tokens), 0) DESC, source ASC"

		rows, err := d.readConn.Query(query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		buckets := make([]model.ToolShareBucket, 0, 8)
		for rows.Next() {
			var bucket model.ToolShareBucket
			if err := rows.Scan(&bucket.Source, &bucket.Tokens, &bucket.TotalCost, &bucket.Events); err != nil {
				return nil, err
			}
			buckets = append(buckets, bucket)
		}
		return buckets, rows.Err()
	}

	query := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_usd), 0), COUNT(*)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	query += " GROUP BY source ORDER BY COALESCE(SUM(input_tokens + output_tokens), 0) DESC, source ASC"

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := make([]model.ToolShareBucket, 0, 8)
	for rows.Next() {
		var bucket model.ToolShareBucket
		if err := rows.Scan(&bucket.Source, &bucket.Tokens, &bucket.TotalCost, &bucket.Events); err != nil {
			return nil, err
		}
		buckets = append(buckets, bucket)
	}
	return buckets, rows.Err()
}

// QueryUsageByFileUUIDs returns the usage rows already stored for a file,
// keyed by UUID. Sources that re-read a transcript use it to skip unchanged
// historical records instead of re-emitting them.
func (d *DB) QueryUsageByFileUUIDs(filePath string, deviceID string) (map[string]model.TokenUsage, error) {
	query := `SELECT uuid, source, model, project, input_tokens, cached_tokens, cache_creation_tokens, output_tokens
		FROM usage_records
		WHERE file_path = ? AND device_id = ? AND uuid IS NOT NULL AND uuid != '' AND COALESCE(superseded, 0) = 0`
	rows, err := d.readConn.Query(query, filePath, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]model.TokenUsage)
	for rows.Next() {
		var u model.TokenUsage
		if err := rows.Scan(&u.UUID, &u.Source, &u.Model, &u.Project, &u.InputTokens, &u.CachedTokens, &u.CacheCreationTokens, &u.OutputTokens); err != nil {
			return nil, err
		}
		out[u.UUID] = u
	}
	return out, rows.Err()
}

func buildQueryStatsSinceSQL(since time.Time, deviceID string, source string) (string, []interface{}) {
	query := `
		SELECT source, model, COUNT(*) as events,
			SUM(input_tokens), SUM(cached_tokens), SUM(cache_creation_tokens), SUM(output_tokens),
			SUM(timed_output_tokens), SUM(duration_ms),
			SUM(CASE WHEN duration_ms > 0 THEN 1 ELSE 0 END),
			SUM(cost_usd)
		FROM usage_records
		WHERE COALESCE(superseded, 0) = 0
	`
	var args []interface{}

	if !since.IsZero() {
		query += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	if !since.IsZero() {
		// Prevent SQLite from scanning all active rows via idx_usage_active_source_model
		// just to avoid a small temp B-tree GROUP BY when a time-range index applies.
		query += `
		GROUP BY +source, +model
		ORDER BY SUM(cost_usd) DESC
	`
	} else {
		query += `
		GROUP BY source, model
		ORDER BY SUM(cost_usd) DESC
	`
	}
	return query, args
}

// QueryStatsSince returns per-model stats since the given time, sorted by cost descending.
func (d *DB) QueryStatsSince(since time.Time, deviceID string, source string) ([]ModelStat, error) {
	query, args := buildQueryStatsSinceSQL(since, deviceID, source)

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := make([]ModelStat, 0, 16)
	for rows.Next() {
		var s ModelStat
		if err := rows.Scan(&s.Source, &s.Model, &s.Events,
			&s.InputTokens, &s.CachedTokens, &s.CacheCreationTokens, &s.OutputTokens,
			&s.TimedOutputTokens, &s.DurationMS, &s.TimedEvents, &s.TotalCost); err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}
	return stats, rows.Err()
}

// QueryProjectStatsSince returns per-project stats since the given time.
func (d *DB) QueryProjectStatsSince(since time.Time, deviceID string, source string) ([]model.ProjectStat, error) {
	query := `
		SELECT COALESCE(project, 'Default') as project, COUNT(*) as events,
			SUM(input_tokens), SUM(cached_tokens), SUM(cache_creation_tokens), SUM(output_tokens),
			SUM(timed_output_tokens), SUM(duration_ms),
			SUM(CASE WHEN duration_ms > 0 THEN 1 ELSE 0 END),
			SUM(cost_usd)
		FROM usage_records
		WHERE COALESCE(superseded, 0) = 0
	`
	var args []interface{}

	if !since.IsZero() {
		query += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		query += " AND source = ?"
		args = append(args, source)
	}

	if !since.IsZero() {
		query += `
		GROUP BY +project
		ORDER BY SUM(cost_usd) DESC
	`
	} else {
		query += `
		GROUP BY project
		ORDER BY SUM(cost_usd) DESC
	`
	}

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := make([]model.ProjectStat, 0, 16)
	for rows.Next() {
		var s model.ProjectStat
		if err := rows.Scan(&s.Project, &s.Events,
			&s.InputTokens, &s.CachedTokens, &s.CacheCreationTokens, &s.OutputTokens,
			&s.TimedOutputTokens, &s.DurationMS, &s.TimedEvents, &s.TotalCost); err != nil {
			return nil, err
		}
		s.CacheHitRate = model.CacheHitRatePercent(s.InputTokens, s.CachedTokens)
		stats = append(stats, s)
	}
	return stats, rows.Err()
}

// QueryUsageRecords returns individual usage records since the given time.
func (d *DB) QueryUsageRecords(since time.Time, deviceID string) ([]UsageRecord, error) {
	query := `SELECT model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
		FROM usage_records WHERE COALESCE(superseded, 0) = 0`
	var args []interface{}

	if !since.IsZero() {
		query += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}

	if deviceID != "" && deviceID != "all" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	records := make([]UsageRecord, 0, 64)
	for rows.Next() {
		var r UsageRecord
		if err := rows.Scan(&r.Model, &r.InputTokens, &r.CachedTokens, &r.CacheCreationTokens, &r.OutputTokens, &r.CostUSD); err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}
