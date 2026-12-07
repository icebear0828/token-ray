package db

import (
	"time"
)

type ModelStat struct {
	Model               string
	Source              string
	Events              int
	InputTokens         int
	CachedTokens        int
	CacheCreationTokens int
	OutputTokens        int
	TimedOutputTokens   int
	DurationMS          int64
	TimedEvents         int
	TotalCost           float64
}
type SourceTotalStat struct {
	Source              string
	Events              int
	InputTokens         int
	CachedTokens        int
	CacheCreationTokens int
	OutputTokens        int
	TotalCost           float64
}
type PeriodStatsWindow struct {
	Label string
	Since time.Time
}

// Chart bucket granularities supported by QueryDailyCostBuckets.
const (
	BucketHourly  = "hourly"
	BucketDaily   = "daily"
	BucketMonthly = "monthly"
)

type PeriodStatsBucket struct {
	Label               string
	Cost                float64
	InputTokens         int
	CachedTokens        int
	CacheCreationTokens int
	OutputTokens        int
	TimedOutputTokens   int
	DurationMS          int64
	TimedEvents         int
}

// UsageRecord represents a single stored usage record for per-row analysis.
type UsageRecord struct {
	Model               string
	InputTokens         int
	CachedTokens        int
	CacheCreationTokens int
	OutputTokens        int
	CostUSD             float64
}

// ModelVariantKey groups model variants under their owning source and canonical model.
type ModelVariantKey struct {
	Source string
	Model  string
}

// ArchiveResult summarizes one ArchiveColdUsage compaction pass.
type ArchiveResult struct {
	ArchivedRows      int64
	PurgedSuperseded  int64
	RollupBuckets     int64
	VariantBuckets    int64
	WatermarksUpdated int64
}
