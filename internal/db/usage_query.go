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

func coldEndBucketExclusive(endExclusive time.Time) string {
	u := endExclusive.UTC()
	if isHourAligned(u) {
		return formatHourBucket(u)
	}
	return formatHourBucket(u.Truncate(time.Hour).Add(time.Hour))
}

// QueryPeriodStatsSince returns total cost and token breakdown since the given time,
// seamlessly merging hot usage_records and cold usage_hourly_rollups.
// source filters by source column (e.g. "Claude Code", "Gemini CLI"); empty means all.
func (d *DB) QueryPeriodStatsSince(since time.Time, deviceID string, source string) (float64, int, int, int, int, error) {
	sinceUTC := since.UTC()
	hotQuery := "SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0) FROM usage_records WHERE " + activeUsagePredicate + " AND julianday(log_timestamp) >= julianday(?)"
	hotArgs := []interface{}{formatLogTimestamp(sinceUTC)}
	if deviceID != "" && deviceID != "all" {
		hotQuery += " AND device_id = ?"
		hotArgs = append(hotArgs, deviceID)
	}
	if source != "" {
		hotQuery += " AND source = ?"
		hotArgs = append(hotArgs, source)
	}

	var hCost sql.NullFloat64
	var hIn, hCached, hCC, hOut sql.NullInt64
	if err := d.readConn.QueryRow(hotQuery, hotArgs...).Scan(&hCost, &hIn, &hCached, &hCC, &hOut); err != nil {
		return 0, 0, 0, 0, 0, err
	}

	coldQuery := "SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0), COALESCE(SUM(output_tokens), 0) FROM usage_hourly_rollups WHERE " + activeUsagePredicate + " AND hour_bucket >= ?"
	coldArgs := []interface{}{formatHourBucket(sinceUTC.Truncate(time.Hour))}
	if deviceID != "" && deviceID != "all" {
		coldQuery += " AND device_id = ?"
		coldArgs = append(coldArgs, deviceID)
	}
	if source != "" {
		coldQuery += " AND source = ?"
		coldArgs = append(coldArgs, source)
	}

	var cCost sql.NullFloat64
	var cIn, cCached, cCC, cOut sql.NullInt64
	if err := d.readConn.QueryRow(coldQuery, coldArgs...).Scan(&cCost, &cIn, &cCached, &cCC, &cOut); err != nil {
		return 0, 0, 0, 0, 0, err
	}

	return hCost.Float64 + cCost.Float64,
		int(hIn.Int64 + cIn.Int64),
		int(hCached.Int64 + cCached.Int64),
		int(hCC.Int64 + cCC.Int64),
		int(hOut.Int64 + cOut.Int64),
		nil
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
	hotQuery := `SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0),
		COALESCE(SUM(output_tokens), 0), COALESCE(SUM(timed_output_tokens), 0),
		COALESCE(SUM(duration_ms), 0), COALESCE(SUM(CASE WHEN COALESCE(duration_ms, 0) > 0 THEN 1 ELSE 0 END), 0)
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	hotArgs := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}
	if deviceID != "" && deviceID != "all" {
		hotQuery += " AND device_id = ?"
		hotArgs = append(hotArgs, deviceID)
	}
	if source != "" {
		hotQuery += " AND source = ?"
		hotArgs = append(hotArgs, source)
	}
	var hot periodGroupAgg
	if err := d.readConn.QueryRow(hotQuery, hotArgs...).Scan(
		&hot.cost, &hot.input, &hot.cached, &hot.cacheCreation,
		&hot.output, &hot.timedOutput, &hot.duration, &hot.timedEvents,
	); err != nil {
		return periodGroupAgg{}, err
	}

	coldQuery := `SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(cached_tokens), 0), COALESCE(SUM(cache_creation_tokens), 0),
		COALESCE(SUM(output_tokens), 0), COALESCE(SUM(timed_output_tokens), 0),
		COALESCE(SUM(duration_ms), 0), COALESCE(SUM(timed_events), 0)
		FROM usage_hourly_rollups
		WHERE ` + activeUsagePredicate + ` AND hour_bucket = ?`
	coldArgs := []interface{}{formatHourBucket(startInclusive.UTC().Truncate(time.Hour))}
	if deviceID != "" && deviceID != "all" {
		coldQuery += " AND device_id = ?"
		coldArgs = append(coldArgs, deviceID)
	}
	if source != "" {
		coldQuery += " AND source = ?"
		coldArgs = append(coldArgs, source)
	}
	var cold periodGroupAgg
	if err := d.readConn.QueryRow(coldQuery, coldArgs...).Scan(
		&cold.cost, &cold.input, &cold.cached, &cold.cacheCreation,
		&cold.output, &cold.timedOutput, &cold.duration, &cold.timedEvents,
	); err != nil {
		return periodGroupAgg{}, err
	}

	hot.add(cold)
	return hot, nil
}

// QueryPeriodStatsBuckets returns multiple period aggregates in a fast rollup
// pass over usage_source_totals (for ALL) and usage_hourly_totals plus at most
// one partial-hour slice per non-hour-aligned window boundary.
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
// for all-time totals and usage_hourly_totals plus partial boundary hour (hot + cold)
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
		partialHotQuery := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0)
			FROM usage_records
			WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
		partialHotArgs := []interface{}{formatLogTimestamp(sinceUTC), formatLogTimestamp(fullStart)}
		if deviceID != "" && deviceID != "all" {
			partialHotQuery += " AND device_id = ?"
			partialHotArgs = append(partialHotArgs, deviceID)
		}
		partialHotQuery += " GROUP BY source"

		pRows, err := d.readConn.Query(partialHotQuery, partialHotArgs...)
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

		partialColdQuery := `SELECT source, COALESCE(SUM(input_tokens + output_tokens), 0)
			FROM usage_hourly_rollups
			WHERE ` + activeUsagePredicate + ` AND hour_bucket = ?`
		partialColdArgs := []interface{}{formatHourBucket(hourFloor)}
		if deviceID != "" && deviceID != "all" {
			partialColdQuery += " AND device_id = ?"
			partialColdArgs = append(partialColdArgs, deviceID)
		}
		partialColdQuery += " GROUP BY source"

		cRows, err := d.readConn.Query(partialColdQuery, partialColdArgs...)
		if err != nil {
			return nil, err
		}
		for cRows.Next() {
			var src string
			var tokens int
			if err := cRows.Scan(&src, &tokens); err != nil {
				cRows.Close()
				return nil, err
			}
			if idx, ok := idxBySource[src]; ok {
				summaries[idx].Tokens24h += tokens
			}
		}
		if err := cRows.Err(); err != nil {
			cRows.Close()
			return nil, err
		}
		if err := cRows.Close(); err != nil {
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

	hotBucketExpr := bucketExpression(granularity)
	coldBucketExpr := hourlyRollupBucketExpression(granularity)

	hotQuery := `SELECT ` + hotBucketExpr + ` AS bucket, cost_usd, input_tokens + output_tokens AS tokens
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(endExclusive)}
	if !startInclusive.IsZero() {
		hotQuery += ` AND julianday(log_timestamp) >= julianday(?)`
		args = append(args, formatLogTimestamp(startInclusive))
	}
	if deviceID != "" && deviceID != "all" {
		hotQuery += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		hotQuery += " AND source = ?"
		args = append(args, source)
	}

	coldQuery := `SELECT ` + coldBucketExpr + ` AS bucket, cost_usd, input_tokens + output_tokens AS tokens
		FROM usage_hourly_rollups
		WHERE ` + activeUsagePredicate + ` AND hour_bucket < ?`
	args = append(args, coldEndBucketExclusive(endExclusive))
	if !startInclusive.IsZero() {
		coldQuery += ` AND hour_bucket >= ?`
		args = append(args, formatHourBucket(startInclusive.UTC().Truncate(time.Hour)))
	}
	if deviceID != "" && deviceID != "all" {
		coldQuery += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		coldQuery += " AND source = ?"
		args = append(args, source)
	}

	query := `SELECT bucket, COALESCE(SUM(cost_usd), 0), COALESCE(SUM(tokens), 0)
		FROM (` + hotQuery + ` UNION ALL ` + coldQuery + `)
		GROUP BY bucket ORDER BY bucket`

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

// QueryCalendarHeatmapBuckets returns non-empty daily token buckets for a
// calendar heatmap. A zero startInclusive means no lower bound (used by ALL).
func (d *DB) QueryCalendarHeatmapBuckets(startInclusive time.Time, endExclusive time.Time, deviceID string, source string) ([]model.CalendarHeatmapBucket, error) {
	if isHourAligned(endExclusive) && (startInclusive.IsZero() || isHourAligned(startInclusive)) {
		return d.queryCalendarHeatmapHourlyTotals(startInclusive, endExclusive, deviceID, source)
	}

	// Non-hour-aligned window (such as 1h/24h rolling views): split into an
	// aligned middle range served from usage_hourly_totals plus at most two
	// narrow partial-hour edge slices served via idx_usage_hot_log_jd.
	endUTC := endExclusive.UTC()
	var fullStart time.Time
	hasLeading := false
	if !startInclusive.IsZero() {
		startUTC := startInclusive.UTC()
		if isHourAligned(startUTC) {
			fullStart = startUTC
		} else {
			hasLeading = true
			fullStart = startUTC.Truncate(time.Hour).Add(time.Hour)
		}
	}
	fullEnd := endUTC.Truncate(time.Hour)
	hasTrailing := !isHourAligned(endUTC)

	// Single-hour or overlapping-edge window: query directly (bounded by <=2h).
	if !startInclusive.IsZero() && !fullStart.Before(fullEnd) {
		return d.queryCalendarHeatmapSlice(startInclusive.UTC(), endUTC, deviceID, source, true)
	}

	byDate := make(map[string]model.CalendarHeatmapBucket, 8)
	mergeBuckets := func(items []model.CalendarHeatmapBucket) {
		for _, item := range items {
			cur := byDate[item.Date]
			cur.Date = item.Date
			cur.Tokens += item.Tokens
			cur.Cost += item.Cost
			cur.Events += item.Events
			byDate[item.Date] = cur
		}
	}

	mid, err := d.queryCalendarHeatmapHourlyTotals(fullStart, fullEnd, deviceID, source)
	if err != nil {
		return nil, err
	}
	mergeBuckets(mid)

	if hasLeading {
		lead, err := d.queryCalendarHeatmapSlice(startInclusive.UTC(), fullStart, deviceID, source, true)
		if err != nil {
			return nil, err
		}
		mergeBuckets(lead)
	}
	if hasTrailing {
		trail, err := d.queryCalendarHeatmapSlice(fullEnd, endUTC, deviceID, source, true)
		if err != nil {
			return nil, err
		}
		mergeBuckets(trail)
	}

	buckets := make([]model.CalendarHeatmapBucket, 0, len(byDate))
	for _, b := range byDate {
		buckets = append(buckets, b)
	}
	slices.SortFunc(buckets, func(a, b model.CalendarHeatmapBucket) int {
		return strings.Compare(a.Date, b.Date)
	})
	return buckets, nil
}

func (d *DB) queryCalendarHeatmapHourlyTotals(startInclusive time.Time, endExclusive time.Time, deviceID string, source string) ([]model.CalendarHeatmapBucket, error) {
	query := `SELECT substr(hour_bucket, 1, 10) AS d, COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(events), 0)
		FROM usage_hourly_totals
		WHERE hour_bucket < ?`
	args := []interface{}{formatHourBucket(endExclusive)}
	if !startInclusive.IsZero() {
		query += " AND hour_bucket >= ?"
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

func (d *DB) queryCalendarHeatmapSlice(startInclusive time.Time, endExclusive time.Time, deviceID string, source string, includeCold bool) ([]model.CalendarHeatmapBucket, error) {
	hotQuery := `SELECT date(log_timestamp) AS d, COALESCE(SUM(input_tokens + output_tokens), 0) AS tokens, COALESCE(SUM(cost_usd), 0) AS cost_usd, COUNT(*) AS events
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}
	if deviceID != "" && deviceID != "all" {
		hotQuery += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		hotQuery += " AND source = ?"
		args = append(args, source)
	}
	hotQuery += " GROUP BY d"

	query := hotQuery
	if includeCold {
		coldQuery := `SELECT substr(hour_bucket, 1, 10) AS d, COALESCE(SUM(input_tokens + output_tokens), 0) AS tokens, COALESCE(SUM(cost_usd), 0) AS cost_usd, COALESCE(SUM(events), 0) AS events
			FROM usage_hourly_rollups
			WHERE ` + activeUsagePredicate + ` AND hour_bucket >= ? AND hour_bucket < ?`
		args = append(args, formatHourBucket(startInclusive.UTC().Truncate(time.Hour)), coldEndBucketExclusive(endExclusive))
		if deviceID != "" && deviceID != "all" {
			coldQuery += " AND device_id = ?"
			args = append(args, deviceID)
		}
		if source != "" {
			coldQuery += " AND source = ?"
			args = append(args, source)
		}
		coldQuery += " GROUP BY d"

		query = `SELECT d, COALESCE(SUM(tokens), 0), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(events), 0)
			FROM (` + hotQuery + ` UNION ALL ` + coldQuery + `)
			GROUP BY d ORDER BY d`
	} else {
		query += " ORDER BY d"
	}

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	buckets := make([]model.CalendarHeatmapBucket, 0, 4)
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

	hotQuery := `SELECT source, input_tokens + output_tokens AS tokens, cost_usd, 1 AS events
		FROM usage_records
		WHERE ` + activeUsagePredicate + ` AND julianday(log_timestamp) >= julianday(?) AND julianday(log_timestamp) < julianday(?)`
	args := []interface{}{formatLogTimestamp(startInclusive), formatLogTimestamp(endExclusive)}
	if deviceID != "" && deviceID != "all" {
		hotQuery += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		hotQuery += " AND source = ?"
		args = append(args, source)
	}

	coldQuery := `SELECT source, input_tokens + output_tokens AS tokens, cost_usd, events
		FROM usage_hourly_rollups
		WHERE ` + activeUsagePredicate + ` AND hour_bucket >= ? AND hour_bucket < ?`
	args = append(args, formatHourBucket(startInclusive.UTC().Truncate(time.Hour)), coldEndBucketExclusive(endExclusive))
	if deviceID != "" && deviceID != "all" {
		coldQuery += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		coldQuery += " AND source = ?"
		args = append(args, source)
	}

	query := `SELECT source, COALESCE(SUM(tokens), 0), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(events), 0)
		FROM (` + hotQuery + ` UNION ALL ` + coldQuery + `)
		GROUP BY source ORDER BY COALESCE(SUM(tokens), 0) DESC, source ASC`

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
	hot := `
		SELECT source, model,
			COUNT(*) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(timed_output_tokens), 0) AS timed_output_tokens,
			COALESCE(SUM(duration_ms), 0) AS duration_ms,
			COALESCE(SUM(CASE WHEN duration_ms > 0 THEN 1 ELSE 0 END), 0) AS timed_events,
			COALESCE(SUM(cost_usd), 0) AS cost_usd
		FROM usage_records
		WHERE ` + activeUsagePredicate
	var args []interface{}
	if !since.IsZero() {
		hot += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}
	if deviceID != "" && deviceID != "all" {
		hot += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		hot += " AND source = ?"
		args = append(args, source)
	}
	hot += " GROUP BY +source, +model"

	cold := `
		SELECT source, model,
			COALESCE(SUM(events), 0) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(timed_output_tokens), 0) AS timed_output_tokens,
			COALESCE(SUM(duration_ms), 0) AS duration_ms,
			COALESCE(SUM(timed_events), 0) AS timed_events,
			COALESCE(SUM(cost_usd), 0) AS cost_usd
		FROM usage_hourly_rollups
		WHERE ` + activeUsagePredicate
	if !since.IsZero() {
		cold += " AND hour_bucket >= ?"
		args = append(args, formatHourBucket(since.UTC().Truncate(time.Hour)))
	}
	if deviceID != "" && deviceID != "all" {
		cold += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		cold += " AND source = ?"
		args = append(args, source)
	}
	cold += " GROUP BY +source, +model"

	query := `
		SELECT source, model,
			COALESCE(SUM(events), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(timed_output_tokens), 0),
			COALESCE(SUM(duration_ms), 0),
			COALESCE(SUM(timed_events), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM (` + hot + ` UNION ALL ` + cold + `)
		GROUP BY source, model
		ORDER BY SUM(cost_usd) DESC, source ASC, model ASC
	`
	return query, args
}

// QueryStatsSince returns per-model stats since the given time, merging hot
// usage_records and cold usage_hourly_rollups, sorted by cost descending.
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

// QueryModelVariantsSince returns per-(source, model) variant rollups scoped to
// the requested time window, device, and source, merging hot usage_records and
// cold usage_model_variants. Only Antigravity records with non-empty raw_model
// produce variants, grouped strictly by (source, model, raw_model) so effort
// tier enums never split a single raw model into fake variants.
func (d *DB) QueryModelVariantsSince(since time.Time, deviceID string, source string) (map[ModelVariantKey][]model.ModelVariant, error) {
	result := make(map[ModelVariantKey][]model.ModelVariant)
	if source != "" && source != antigravitySourceName {
		return result, nil
	}

	hot := `
		SELECT source, model, TRIM(raw_model) AS raw_model, TRIM(COALESCE(model_enum, '')) AS model_enum,
			COUNT(*) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(cost_usd), 0) AS cost_usd,
			COALESCE(strftime('%Y-%m-%dT%H:%M:%SZ', MAX(log_timestamp)), '') AS last_seen
		FROM usage_records
		WHERE ` + activeUsagePredicate + `
			AND source = '` + antigravitySourceName + `'
			AND TRIM(COALESCE(raw_model, '')) != ''`
	var args []interface{}
	if !since.IsZero() {
		hot += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}
	if deviceID != "" && deviceID != "all" {
		hot += " AND device_id = ?"
		args = append(args, deviceID)
	}
	hot += " GROUP BY +source, +model, TRIM(raw_model), TRIM(COALESCE(model_enum, ''))"

	cold := `
		SELECT source, model, TRIM(raw_model) AS raw_model, TRIM(COALESCE(model_enum, '')) AS model_enum,
			COALESCE(SUM(events), 0) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(cost_usd), 0) AS cost_usd,
			COALESCE(MAX(last_seen), '') AS last_seen
		FROM usage_model_variants
		WHERE ` + activeUsagePredicate + `
			AND source = '` + antigravitySourceName + `'
			AND TRIM(COALESCE(raw_model, '')) != ''`
	if !since.IsZero() {
		cold += " AND hour_bucket >= ?"
		args = append(args, formatHourBucket(since.UTC().Truncate(time.Hour)))
	}
	if deviceID != "" && deviceID != "all" {
		cold += " AND device_id = ?"
		args = append(args, deviceID)
	}
	cold += " GROUP BY +source, +model, TRIM(raw_model), TRIM(COALESCE(model_enum, ''))"

	query := `
		SELECT source, model, raw_model,
			CASE
				WHEN COUNT(DISTINCT NULLIF(model_enum, '')) = 1 THEN COALESCE(MAX(NULLIF(model_enum, '')), '')
				ELSE ''
			END AS model_enum,
			COALESCE(SUM(events), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(cost_usd), 0),
			COALESCE(MAX(last_seen), '')
		FROM (` + hot + ` UNION ALL ` + cold + `)
		GROUP BY source, model, raw_model
		ORDER BY source ASC, model ASC, SUM(events) DESC, SUM(cost_usd) DESC, raw_model ASC
	`

	rows, err := d.readConn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var key ModelVariantKey
		var v model.ModelVariant
		if err := rows.Scan(
			&key.Source, &key.Model, &v.RawModel, &v.ModelEnum,
			&v.Events, &v.InputTokens, &v.CachedTokens, &v.CacheCreationTokens, &v.OutputTokens,
			&v.CostUSD, &v.LastSeen,
		); err != nil {
			return nil, err
		}
		result[key] = append(result[key], v)
	}
	return result, rows.Err()
}

// QueryProjectStatsSince returns per-project stats since the given time,
// merging hot usage_records and cold usage_hourly_rollups.
func (d *DB) QueryProjectStatsSince(since time.Time, deviceID string, source string) ([]model.ProjectStat, error) {
	hot := `
		SELECT COALESCE(project, 'Default') AS project,
			COUNT(*) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(timed_output_tokens), 0) AS timed_output_tokens,
			COALESCE(SUM(duration_ms), 0) AS duration_ms,
			COALESCE(SUM(CASE WHEN duration_ms > 0 THEN 1 ELSE 0 END), 0) AS timed_events,
			COALESCE(SUM(cost_usd), 0) AS cost_usd
		FROM usage_records
		WHERE ` + activeUsagePredicate
	var args []interface{}
	if !since.IsZero() {
		hot += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}
	if deviceID != "" && deviceID != "all" {
		hot += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		hot += " AND source = ?"
		args = append(args, source)
	}
	hot += " GROUP BY +COALESCE(project, 'Default')"

	cold := `
		SELECT COALESCE(project, 'Default') AS project,
			COALESCE(SUM(events), 0) AS events,
			COALESCE(SUM(input_tokens), 0) AS input_tokens,
			COALESCE(SUM(cached_tokens), 0) AS cached_tokens,
			COALESCE(SUM(cache_creation_tokens), 0) AS cache_creation_tokens,
			COALESCE(SUM(output_tokens), 0) AS output_tokens,
			COALESCE(SUM(timed_output_tokens), 0) AS timed_output_tokens,
			COALESCE(SUM(duration_ms), 0) AS duration_ms,
			COALESCE(SUM(timed_events), 0) AS timed_events,
			COALESCE(SUM(cost_usd), 0) AS cost_usd
		FROM usage_hourly_rollups
		WHERE ` + activeUsagePredicate
	if !since.IsZero() {
		cold += " AND hour_bucket >= ?"
		args = append(args, formatHourBucket(since.UTC().Truncate(time.Hour)))
	}
	if deviceID != "" && deviceID != "all" {
		cold += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if source != "" {
		cold += " AND source = ?"
		args = append(args, source)
	}
	cold += " GROUP BY +COALESCE(project, 'Default')"

	query := `
		SELECT project,
			COALESCE(SUM(events), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(cached_tokens), 0),
			COALESCE(SUM(cache_creation_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			COALESCE(SUM(timed_output_tokens), 0),
			COALESCE(SUM(duration_ms), 0),
			COALESCE(SUM(timed_events), 0),
			COALESCE(SUM(cost_usd), 0)
		FROM (` + hot + ` UNION ALL ` + cold + `)
		GROUP BY project
		ORDER BY SUM(cost_usd) DESC, project ASC
	`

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

// QueryUsageRecords returns usage records since the given time across both hot
// usage_records and cold usage_hourly_rollups (used by BuildCacheSavings).
func (d *DB) QueryUsageRecords(since time.Time, deviceID string) ([]UsageRecord, error) {
	hot := `SELECT model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
		FROM usage_records WHERE ` + activeUsagePredicate
	var args []interface{}
	if !since.IsZero() {
		hot += " AND julianday(log_timestamp) >= julianday(?)"
		args = append(args, formatLogTimestamp(since))
	}
	if deviceID != "" && deviceID != "all" {
		hot += " AND device_id = ?"
		args = append(args, deviceID)
	}

	cold := `SELECT model, input_tokens, cached_tokens, cache_creation_tokens, output_tokens, cost_usd
		FROM usage_hourly_rollups WHERE ` + activeUsagePredicate
	if !since.IsZero() {
		cold += " AND hour_bucket >= ?"
		args = append(args, formatHourBucket(since.UTC().Truncate(time.Hour)))
	}
	if deviceID != "" && deviceID != "all" {
		cold += " AND device_id = ?"
		args = append(args, deviceID)
	}

	query := hot + " UNION ALL " + cold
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
