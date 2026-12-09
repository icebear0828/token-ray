package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"ai-flight-dashboard/internal/dashboard"
	"ai-flight-dashboard/internal/db"
)

const agyConvDBOffsetPrefix = "agy:convdb:"

func supersedeLocalLegacyAntigravityRPC(database *db.DB, deviceID string) (int64, error) {
	var total int64
	for _, dev := range localRepairDeviceIDs(deviceID) {
		if dev == "" {
			continue
		}
		n, err := database.SupersedeLegacyAntigravityRPCByOffsetPrefix(dev, agyConvDBOffsetPrefix)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// runStartupHotColdMigration runs once after the initial source scan (so
// convdb backfill UPSERTs existing Antigravity rows in-place first). It marks
// superseded local legacy RPC rows for backfilled cascades, folds >48h rows
// into cold rollups + variants + session watermarks, runs VACUUM, and sets
// migration:hot-cold-tier-v1.
func runStartupHotColdMigration(database *db.DB, deviceID string, statsCache *dashboard.StatsCache, cutoff time.Time) (db.ArchiveResult, bool, error) {
	done, err := database.GetOffset(db.HotColdTierMigrationKey)
	if err != nil {
		return db.ArchiveResult{}, false, err
	}
	if done == 1 {
		return db.ArchiveResult{}, false, nil
	}

	if superseded, err := supersedeLocalLegacyAntigravityRPC(database, deviceID); err != nil {
		log.Printf("Failed to supersede legacy Antigravity RPC rows before hot-cold migration: %v", err)
	} else if superseded > 0 {
		fmt.Printf("🧹 Superseded %d legacy local Antigravity RPC rows before archiving.\n", superseded)
	}

	res, ran, err := database.RunHotColdMigrationIfNeeded(cutoff)
	if err != nil {
		return res, ran, err
	}
	if ran && statsCache != nil {
		statsCache.Clear()
	}
	return res, ran, nil
}

func runPeriodicArchiver(ctx context.Context, database *db.DB, statsCache *dashboard.StatsCache, retention time.Duration, interval time.Duration) {
	if retention <= 0 {
		retention = db.DefaultHotRetention
	}
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cutoff := time.Now().UTC().Add(-retention)
			res, err := database.ArchiveColdUsage(cutoff)
			if err != nil {
				log.Printf("Periodic cold usage archive failed: %v", err)
				continue
			}
			if res.ArchivedRows > 0 || res.PurgedSuperseded > 0 {
				if statsCache != nil {
					statsCache.Clear()
				}
				log.Printf("Archived %d cold usage rows (%d rollup buckets, %d variant buckets, %d purged tombstones)",
					res.ArchivedRows, res.RollupBuckets, res.VariantBuckets, res.PurgedSuperseded)
			}
		}
	}
}
