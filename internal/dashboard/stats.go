package dashboard

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"ai-flight-dashboard/internal/calculator"
	"ai-flight-dashboard/internal/db"
	"ai-flight-dashboard/internal/model"
)

var defaultPeriodWindows = []struct {
	label string
	dur   time.Duration
}{
	{"1h", 1 * time.Hour},
	{"24h", 24 * time.Hour},
	{"7d", 7 * 24 * time.Hour},
	{"30d", 30 * 24 * time.Hour},
	{"3mo", 90 * 24 * time.Hour},
	{"6mo", 180 * 24 * time.Hour},
	{"1y", 365 * 24 * time.Hour},
}

// periodDurations maps the dashboard time-window labels to their lookback
// duration. ALL has no lookback and is handled separately.
var periodDurations = map[string]time.Duration{
	"1h":  1 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"3mo": 90 * 24 * time.Hour,
	"6mo": 180 * 24 * time.Hour,
	"1y":  365 * 24 * time.Hour,
}

// NormalizePeriod normalizes an incoming period query value. The boolean is
// false when the value is not a recognized window. Empty input means ALL so
// older clients keep working.
func NormalizePeriod(period string) (string, bool) {
	trimmed := strings.TrimSpace(period)
	if trimmed == "" {
		return "ALL", true
	}
	lower := strings.ToLower(trimmed)
	if lower == "all" {
		return "ALL", true
	}
	if _, ok := periodDurations[lower]; ok {
		return lower, true
	}
	return "ALL", false
}

// CanonicalPeriod returns the normalized period, falling back to ALL.
func CanonicalPeriod(period string) string {
	canonical, _ := NormalizePeriod(period)
	return canonical
}

// PeriodSince returns the lookback boundary for a period. A zero time means
// all-time (no lower bound).
func PeriodSince(now time.Time, period string) time.Time {
	duration, ok := periodDurations[CanonicalPeriod(period)]
	if !ok {
		return time.Time{}
	}
	return now.Add(-duration)
}

// BuildPeriodCosts returns the standard dashboard windows plus ALL, using the
// shared window definitions. The TUI renders these directly.
func BuildPeriodCosts(database *db.DB, deviceID string, source string) ([]model.PeriodCost, error) {
	return buildPeriodCosts(database, time.Now().UTC(), normalizeDeviceID(deviceID), source)
}

// BuildStats constructs the dashboard stats response used by both the HTTP API
// and the Wails desktop binding.
func BuildStats(database *db.DB, calc *calculator.Calculator, deviceID string, source string, period string, isPaused bool) (*model.StatsResponse, error) {
	return BuildStatsWithCache(nil, database, calc, deviceID, source, period, isPaused)
}

// BuildStatsWithCache constructs the full dashboard stats response while reusing
// period-invariant slices (periods, 30-day heatmap/tool share, devices) cached in cache.
func BuildStatsWithCache(cache *StatsCache, database *db.DB, calc *calculator.Calculator, deviceID string, source string, period string, isPaused bool) (*model.StatsResponse, error) {
	now := time.Now().UTC()

	deviceID = normalizeDeviceID(deviceID)
	period = CanonicalPeriod(period)
	since := PeriodSince(now, period)

	var (
		shared      sharedStatsValue
		granularity string
		dailyCosts  []model.DailyCostBucket
		stats       []db.ModelStat
		variants    map[db.ModelVariantKey][]model.ModelVariant
		deviceInfos []model.DeviceInfo
		projects    []model.ProjectStat
		errShared   error
		errDaily    error
		errStats    error
		errVariants error
		errDevices  error
		errProjects error
	)

	var wg sync.WaitGroup
	wg.Add(6)
	go func() {
		defer wg.Done()
		shared, errShared = getSharedSummary(cache, database, now, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		granularity, dailyCosts, errDaily = buildDailyCosts(database, now, deviceID, source, period)
	}()
	go func() {
		defer wg.Done()
		stats, errStats = database.QueryStatsSince(since, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		variants, errVariants = database.QueryModelVariantsSince(since, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		deviceInfos, errDevices = getDeviceInfos(cache, database)
	}()
	go func() {
		defer wg.Done()
		projects, errProjects = database.QueryProjectStatsSince(since, deviceID, source)
	}()
	wg.Wait()

	for _, err := range []error{errShared, errDaily, errStats, errVariants, errDevices, errProjects} {
		if err != nil {
			return nil, err
		}
	}

	sources := buildSourcesFromModelStats(stats, variants, calc)

	return &model.StatsResponse{
		Periods: shared.Periods,
		Charts: model.StatsCharts{
			Granularity:     granularity,
			DailyCosts:      dailyCosts,
			CalendarHeatmap: shared.CalendarHeatmap,
			ToolShare:       shared.ToolShare,
		},
		Sources:  sources,
		Devices:  deviceInfos,
		Projects: projects,
		IsPaused: isPaused,
	}, nil
}

func BuildStatsSummary(database *db.DB, calc *calculator.Calculator, deviceID string, source string, period string, isPaused bool) (*model.StatsResponse, error) {
	return BuildStatsSummaryWithCache(nil, database, calc, deviceID, source, period, isPaused)
}

// BuildStatsSummaryWithCache constructs the summary stats response while reusing
// period-invariant slices (periods, 30-day heatmap/tool share, devices) cached in cache.
func BuildStatsSummaryWithCache(cache *StatsCache, database *db.DB, _ *calculator.Calculator, deviceID string, source string, period string, isPaused bool) (*model.StatsResponse, error) {
	now := time.Now().UTC()
	deviceID = normalizeDeviceID(deviceID)
	period = CanonicalPeriod(period)
	since := PeriodSince(now, period)

	var (
		shared      sharedStatsValue
		granularity string
		dailyCosts  []model.DailyCostBucket
		stats       []db.SourceTotalStat
		deviceInfos []model.DeviceInfo
		errShared   error
		errDaily    error
		errStats    error
		errDevices  error
	)

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		shared, errShared = getSharedSummary(cache, database, now, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		granularity, dailyCosts, errDaily = buildDailyCosts(database, now, deviceID, source, period)
	}()
	go func() {
		defer wg.Done()
		stats, errStats = database.QuerySourceTotalsSince(since, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		deviceInfos, errDevices = getDeviceInfos(cache, database)
	}()
	wg.Wait()

	for _, err := range []error{errShared, errDaily, errStats, errDevices} {
		if err != nil {
			return nil, err
		}
	}

	sources := make([]model.SourceStats, 0, len(stats))
	for _, stat := range stats {
		sources = append(sources, model.SourceStats{
			Name:               stat.Source,
			TotalInput:         stat.InputTokens,
			TotalCached:        stat.CachedTokens,
			TotalCacheCreation: stat.CacheCreationTokens,
			TotalOutput:        stat.OutputTokens,
			TotalCost:          stat.TotalCost,
			TotalEvents:        stat.Events,
			CacheHitRate:       model.CacheHitRatePercent(stat.InputTokens, stat.CachedTokens),
		})
	}
	slices.SortFunc(sources, func(a, b model.SourceStats) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return &model.StatsResponse{
		Periods: shared.Periods,
		Charts: model.StatsCharts{
			Granularity:     granularity,
			DailyCosts:      dailyCosts,
			CalendarHeatmap: shared.CalendarHeatmap,
			ToolShare:       shared.ToolShare,
		},
		Sources:  sources,
		Devices:  deviceInfos,
		IsPaused: isPaused,
	}, nil
}

func BuildStatsDetails(database *db.DB, calc *calculator.Calculator, deviceID string, source string, period string, isPaused bool) (*model.StatsResponse, error) {
	deviceID = normalizeDeviceID(deviceID)
	period = CanonicalPeriod(period)
	since := PeriodSince(time.Now().UTC(), period)

	var (
		stats       []db.ModelStat
		variants    map[db.ModelVariantKey][]model.ModelVariant
		projects    []model.ProjectStat
		errStats    error
		errVariants error
		errProjects error
	)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		stats, errStats = database.QueryStatsSince(since, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		variants, errVariants = database.QueryModelVariantsSince(since, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		projects, errProjects = database.QueryProjectStatsSince(since, deviceID, source)
	}()
	wg.Wait()

	if errStats != nil {
		return nil, errStats
	}
	if errVariants != nil {
		return nil, errVariants
	}
	if errProjects != nil {
		return nil, errProjects
	}

	sources := buildSourcesFromModelStats(stats, variants, calc)

	return &model.StatsResponse{
		Sources:  sources,
		Projects: projects,
		IsPaused: isPaused,
	}, nil
}

func getSharedSummary(cache *StatsCache, database *db.DB, now time.Time, deviceID string, source string) (sharedStatsValue, error) {
	build := func() (sharedStatsValue, error) {
		return buildSharedSummary(database, now, deviceID, source)
	}
	if cache == nil {
		return build()
	}
	return cache.getOrBuildShared(sharedStatsKey{DeviceID: deviceID, Source: source}, build)
}

func getDeviceInfos(cache *StatsCache, database *db.DB) ([]model.DeviceInfo, error) {
	build := func() ([]model.DeviceInfo, error) {
		return buildDeviceInfos(database)
	}
	if cache == nil {
		return build()
	}
	return cache.getOrBuildDevices(build)
}

func buildSharedSummary(database *db.DB, now time.Time, deviceID string, source string) (sharedStatsValue, error) {
	const chartDays = 30
	today := startOfDay(now)
	heatmapStart := today.AddDate(0, 0, -(chartDays - 1))
	heatmapEnd := heatmapStart.AddDate(0, 0, chartDays)

	var (
		periods    []model.PeriodCost
		heatmap    []model.CalendarHeatmapBucket
		toolShare  []model.ToolShareBucket
		errPeriods error
		errHeatmap error
		errShare   error
	)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		periods, errPeriods = buildPeriodCosts(database, now, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		heatmap, errHeatmap = database.QueryCalendarHeatmapBuckets(heatmapStart, heatmapEnd, deviceID, source)
	}()
	go func() {
		defer wg.Done()
		toolShare, errShare = database.QueryToolShareBuckets(heatmapStart, heatmapEnd, deviceID, "")
	}()
	wg.Wait()

	for _, err := range []error{errPeriods, errHeatmap, errShare} {
		if err != nil {
			return sharedStatsValue{}, err
		}
	}

	return sharedStatsValue{
		Periods:         periods,
		CalendarHeatmap: fillCalendarHeatmap(heatmapStart, chartDays, heatmap),
		ToolShare:       toolShare,
	}, nil
}

func buildDailyCosts(database *db.DB, now time.Time, deviceID string, source string, period string) (string, []model.DailyCostBucket, error) {
	granularity, start, end, count := chartWindow(now, period)
	costBuckets, err := database.QueryDailyCostBuckets(start, end, granularity, deviceID, source)
	if err != nil {
		return "", nil, err
	}
	return granularity, fillCostBuckets(granularity, start, end, count, costBuckets), nil
}

func normalizeDeviceID(deviceID string) string {
	if deviceID == "all" {
		return ""
	}
	return deviceID
}

func buildPeriodCosts(database *db.DB, now time.Time, deviceID string, source string) ([]model.PeriodCost, error) {
	periodWindows := make([]db.PeriodStatsWindow, 0, len(defaultPeriodWindows)+1)
	for _, win := range defaultPeriodWindows {
		periodWindows = append(periodWindows, db.PeriodStatsWindow{
			Label: win.label,
			Since: now.Add(-win.dur),
		})
	}
	periodWindows = append(periodWindows, db.PeriodStatsWindow{Label: "ALL"})

	periodBuckets, err := database.QueryPeriodStatsBuckets(periodWindows, deviceID, source)
	if err != nil {
		return nil, err
	}
	periods := make([]model.PeriodCost, 0, len(periodBuckets))
	for _, bucket := range periodBuckets {
		periods = append(periods, model.PeriodCost{
			Label:               bucket.Label,
			Cost:                bucket.Cost,
			InputTokens:         bucket.InputTokens,
			CachedTokens:        bucket.CachedTokens,
			CacheCreationTokens: bucket.CacheCreationTokens,
			OutputTokens:        bucket.OutputTokens,
			TimedOutputTokens:   bucket.TimedOutputTokens,
			DurationMS:          bucket.DurationMS,
			TimedEvents:         bucket.TimedEvents,
			CacheHitRate:        model.CacheHitRatePercent(bucket.InputTokens, bucket.CachedTokens),
		})
	}
	return periods, nil
}

// chartWindow resolves the bucket granularity and range for a period. count is
// the number of buckets to emit; zero means "derive from the earliest record"
// (all-time).
func chartWindow(now time.Time, period string) (granularity string, start time.Time, end time.Time, count int) {
	switch CanonicalPeriod(period) {
	case "1h":
		granularity = db.BucketHourly
		end = now.Truncate(time.Hour).Add(time.Hour)
		// Two hourly buckets so the current (partial) hour is shown alongside
		// the previous hour rather than a single misleading partial bar.
		count = 2
	case "24h":
		granularity = db.BucketHourly
		end = now.Truncate(time.Hour).Add(time.Hour)
		count = 24
	case "7d":
		granularity = db.BucketDaily
		end = startOfDay(now).AddDate(0, 0, 1)
		count = 7
	case "30d":
		granularity = db.BucketDaily
		end = startOfDay(now).AddDate(0, 0, 1)
		count = 30
	case "3mo":
		granularity = db.BucketDaily
		end = startOfDay(now).AddDate(0, 0, 1)
		count = 90
	case "6mo":
		granularity = db.BucketMonthly
		end = startOfMonth(now).AddDate(0, 1, 0)
		count = 6
	case "1y":
		granularity = db.BucketMonthly
		end = startOfMonth(now).AddDate(0, 1, 0)
		count = 12
	default:
		granularity = db.BucketMonthly
		end = startOfMonth(now).AddDate(0, 1, 0)
		count = 0
	}

	if count > 0 {
		start = advanceBucket(granularity, end, -count)
	}
	return granularity, start, end, count
}

func fillCostBuckets(granularity string, start time.Time, end time.Time, count int, buckets []model.DailyCostBucket) []model.DailyCostBucket {
	if count == 0 {
		if len(buckets) == 0 {
			return []model.DailyCostBucket{}
		}
		start = parseBucketStart(granularity, buckets[0].Date)
		if start.IsZero() {
			return buckets
		}
	}

	capHint := count
	if capHint <= 0 {
		if granularity == db.BucketMonthly {
			capHint = (end.Year()-start.Year())*12 + int(end.Month()-start.Month())
		}
		if capHint < len(buckets) {
			capHint = len(buckets)
		}
		if capHint < 1 {
			capHint = 1
		}
	}

	filled := make([]model.DailyCostBucket, 0, capHint)
	idx := 0
	for cursor := start; cursor.Before(end); cursor = nextBucketStart(granularity, cursor) {
		key := formatBucketKey(granularity, cursor)
		for idx < len(buckets) && buckets[idx].Date < key {
			idx++
		}
		var bucket model.DailyCostBucket
		if idx < len(buckets) && buckets[idx].Date == key {
			bucket = buckets[idx]
			idx++
		} else {
			bucket = model.DailyCostBucket{Date: key}
		}
		filled = append(filled, bucket)
		if count > 0 && len(filled) >= count {
			break
		}
	}
	return filled
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func startOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func nextBucketStart(granularity string, t time.Time) time.Time {
	switch granularity {
	case db.BucketHourly:
		return t.Add(time.Hour)
	case db.BucketMonthly:
		return t.AddDate(0, 1, 0)
	default:
		return t.AddDate(0, 0, 1)
	}
}

// advanceBucket moves t by n buckets (n may be negative).
func advanceBucket(granularity string, t time.Time, n int) time.Time {
	switch granularity {
	case db.BucketHourly:
		return t.Add(time.Duration(n) * time.Hour)
	case db.BucketMonthly:
		return t.AddDate(0, n, 0)
	default:
		return t.AddDate(0, 0, n)
	}
}

func formatBucketKey(granularity string, t time.Time) string {
	switch granularity {
	case db.BucketHourly:
		return t.Format("2006-01-02 15:00")
	case db.BucketMonthly:
		return t.Format("2006-01")
	default:
		return t.Format("2006-01-02")
	}
}

func parseBucketStart(granularity string, value string) time.Time {
	var layout string
	switch granularity {
	case db.BucketHourly:
		layout = "2006-01-02 15:00"
	case db.BucketMonthly:
		layout = "2006-01"
	default:
		layout = "2006-01-02"
	}
	t, err := time.Parse(layout, value)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func fillCalendarHeatmap(start time.Time, days int, buckets []model.CalendarHeatmapBucket) []model.CalendarHeatmapBucket {
	filled := make([]model.CalendarHeatmapBucket, 0, days)
	idx := 0
	for offset := 0; offset < days; offset++ {
		date := start.AddDate(0, 0, offset).Format("2006-01-02")
		for idx < len(buckets) && buckets[idx].Date < date {
			idx++
		}
		var bucket model.CalendarHeatmapBucket
		if idx < len(buckets) && buckets[idx].Date == date {
			bucket = buckets[idx]
			idx++
		} else {
			bucket = model.CalendarHeatmapBucket{Date: date}
		}
		filled = append(filled, bucket)
	}
	return filled
}

func buildSourcesFromModelStats(stats []db.ModelStat, variants map[db.ModelVariantKey][]model.ModelVariant, calc *calculator.Calculator) []model.SourceStats {
	sources := make([]model.SourceStats, 0, 8)
	for _, s := range stats {
		idx := -1
		for i := range sources {
			if sources[i].Name == s.Source {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = len(sources)
			sources = append(sources, model.SourceStats{
				Name:   s.Source,
				Models: make([]model.ModelStats, 0, 4),
			})
		}
		src := &sources[idx]
		price, _ := calc.GetModelPrice(s.Model)
		var modelVariants []model.ModelVariant
		if len(variants) > 0 {
			if v := variants[db.ModelVariantKey{Source: s.Source, Model: s.Model}]; len(v) > 0 {
				modelVariants = append([]model.ModelVariant(nil), v...)
			}
		}
		src.Models = append(src.Models, model.ModelStats{
			Model:                  s.Model,
			Events:                 s.Events,
			InputTokens:            s.InputTokens,
			CachedTokens:           s.CachedTokens,
			CacheCreationTokens:    s.CacheCreationTokens,
			OutputTokens:           s.OutputTokens,
			TimedOutputTokens:      s.TimedOutputTokens,
			DurationMS:             s.DurationMS,
			TimedEvents:            s.TimedEvents,
			TotalCost:              s.TotalCost,
			CacheHitRate:           model.CacheHitRatePercent(s.InputTokens, s.CachedTokens),
			InputPricePerM:         price.InputPricePerM,
			CachedPricePerM:        price.CachedPricePerM,
			CacheCreationPricePerM: price.CacheCreationPricePerM,
			OutputPricePerM:        price.OutputPricePerM,
			Variants:               modelVariants,
		})
		src.TotalInput += s.InputTokens
		src.TotalCached += s.CachedTokens
		src.TotalCacheCreation += s.CacheCreationTokens
		src.TotalOutput += s.OutputTokens
		src.TotalTimedOutput += s.TimedOutputTokens
		src.TotalDurationMS += s.DurationMS
		src.TotalTimedEvents += s.TimedEvents
		src.TotalCost += s.TotalCost
		src.TotalEvents += s.Events
	}

	for i := range sources {
		sources[i].CacheHitRate = model.CacheHitRatePercent(sources[i].TotalInput, sources[i].TotalCached)
	}
	slices.SortFunc(sources, func(a, b model.SourceStats) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return sources
}

func buildDeviceInfos(database *db.DB) ([]model.DeviceInfo, error) {
	devices, err := database.QueryDevices()
	if err != nil {
		return nil, err
	}
	aliases, err := database.GetDeviceAliases()
	if err != nil {
		return nil, err
	}

	deviceInfos := make([]model.DeviceInfo, 0, len(devices))
	for _, id := range devices {
		name := id
		if alias, ok := aliases[id]; ok && alias != "" {
			name = alias
		}
		deviceInfos = append(deviceInfos, model.DeviceInfo{ID: id, DisplayName: name})
	}
	return deviceInfos, nil
}

// BuildTokenSummary constructs the lightweight aggregate advertised to LAN
// peers during discovery.
func BuildTokenSummary(database *db.DB, deviceID string) (model.TokenSummary, error) {
	deviceID = normalizeDeviceID(deviceID)

	now := time.Now().UTC()
	sources, err := database.QueryTokenSourceSummaries(now.Add(-24*time.Hour), deviceID)
	if err != nil {
		return model.TokenSummary{}, err
	}

	var tokens24h int
	var tokensTotal int
	var costTotal float64
	for _, source := range sources {
		tokens24h += source.Tokens24h
		tokensTotal += source.TokensTotal
		costTotal += source.CostTotal
	}

	return model.TokenSummary{
		Tokens24h:   tokens24h,
		TokensTotal: tokensTotal,
		CostTotal:   costTotal,
		Sources:     sources,
	}, nil
}
