package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"ai-flight-dashboard/internal/source"
)

const (
	defaultFullInterval = time.Minute
	defaultHotWindow    = 24 * time.Hour
	defaultColdInterval = 5 * time.Minute
)

// Runner owns the incremental-scan cadence for one line-oriented source:
// fast hot-file checks on every tick, directory discovery walks every
// FullInterval (skipping lstat on unchanged known cold files in unchanged
// directories), and full cold-file sweeps every ColdInterval. It also
// serializes scans so overlapping filesystem events cannot read the same file
// twice.
type Runner struct {
	Dirs         func() []string
	Parser       source.LineParser
	Match        func(string) bool
	FullInterval time.Duration
	HotWindow    time.Duration
	ColdInterval time.Duration

	mu            sync.Mutex
	scanMu        sync.Mutex
	lastFull      time.Time
	lastColdSweep time.Time
	hotFiles      map[string]struct{}
	dirMtimes     map[string]time.Time
	offsetsCache  map[string]int64
	offsetsVer    uint64
	hasOffsetsVer bool
	statHook      func(path string)
}

func (r *Runner) Scan(ctx context.Context, sink source.JSONLStore) error {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()

	var dirs []string
	if r.Dirs != nil {
		dirs = r.Dirs()
	}
	if len(dirs) == 0 {
		return nil
	}

	now := time.Now()
	full := r.shouldFullScan(now)
	coldSweep := full && r.shouldColdSweep(now)
	hotWindow := r.effectiveHotWindow()

	s := NewWithParser(sink, r.Parser, r.Match)
	offsets, offsetReset := r.loadCachedOffsets(s, sink, full)
	if offsetReset {
		// Any known file under dirs whose offset dropped to 0 must be promoted
		// back to the hot set immediately (e.g. migration backfill / reset).
		for path, off := range offsets {
			if off == 0 && s.match(path) && underDirs(path, dirs) {
				r.markHot(path)
			}
		}
	}

	if full {
		_, err := r.walkDirs(ctx, s, dirs, offsets, coldSweep, hotWindow, now)
		r.syncOffsetVersion(sink)
		return err
	}

	_, err := r.scanHotFiles(ctx, s, dirs, offsets, hotWindow, now)
	r.syncOffsetVersion(sink)
	return err
}

func (r *Runner) ScanFile(ctx context.Context, path string, sink source.JSONLStore) error {
	r.scanMu.Lock()
	defer r.scanMu.Unlock()

	s := NewWithParser(sink, r.Parser, r.Match)
	if !s.match(path) {
		return nil
	}
	_, err := s.ScanFile(path)
	if err == nil {
		r.markHot(path)
		if r.offsetsCache != nil {
			if off, oerr := sink.Offset(path); oerr == nil {
				r.offsetsCache[path] = off
			}
		}
		r.syncOffsetVersion(sink)
	}
	return err
}

func (r *Runner) effectiveFullInterval() time.Duration {
	if r.FullInterval <= 0 {
		return defaultFullInterval
	}
	return r.FullInterval
}

func (r *Runner) effectiveHotWindow() time.Duration {
	if r.HotWindow <= 0 {
		return defaultHotWindow
	}
	return r.HotWindow
}

func (r *Runner) effectiveColdInterval() time.Duration {
	if r.ColdInterval <= 0 {
		return defaultColdInterval
	}
	return r.ColdInterval
}

func (r *Runner) shouldFullScan(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	interval := r.effectiveFullInterval()
	if r.lastFull.IsZero() || now.Sub(r.lastFull) >= interval {
		r.lastFull = now
		return true
	}
	return false
}

func (r *Runner) shouldColdSweep(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	interval := r.effectiveColdInterval()
	if r.lastColdSweep.IsZero() || now.Sub(r.lastColdSweep) >= interval {
		r.lastColdSweep = now
		return true
	}
	return false
}

func (r *Runner) markHot(path string) {
	if r.hotFiles == nil {
		r.hotFiles = make(map[string]struct{})
	}
	r.hotFiles[path] = struct{}{}
}

func (r *Runner) loadCachedOffsets(s *Scanner, sink source.JSONLStore, force bool) (map[string]int64, bool) {
	if ver, ok := sink.(source.OffsetVersioner); ok {
		cur := ver.OffsetVersion()
		if !force && r.hasOffsetsVer && r.offsetsCache != nil && cur == r.offsetsVer {
			return r.offsetsCache, false
		}
		prev := r.offsetsCache
		loaded := s.loadOffsets()
		if loaded != nil {
			changed := r.hasOffsetsVer && cur != r.offsetsVer
			r.offsetsCache = loaded
			r.offsetsVer = cur
			r.hasOffsetsVer = true
			// Only report potential resets when an offset actually decreased or
			// disappeared compared to our previous snapshot.
			if changed && prev != nil {
				for path, off := range loaded {
					if off == 0 && prev[path] > 0 {
						return loaded, true
					}
				}
			}
			return loaded, false
		}
		return nil, false
	}
	return s.loadOffsets(), false
}

func (r *Runner) syncOffsetVersion(sink source.JSONLStore) {
	if ver, ok := sink.(source.OffsetVersioner); ok && r.offsetsCache != nil {
		r.offsetsVer = ver.OffsetVersion()
		r.hasOffsetsVer = true
	}
}

func (r *Runner) walkDirs(ctx context.Context, s *Scanner, dirs []string, offsets map[string]int64, coldSweep bool, hotWindow time.Duration, now time.Time) (int, error) {
	if r.hotFiles == nil {
		r.hotFiles = make(map[string]struct{})
	}
	if r.dirMtimes == nil {
		r.dirMtimes = make(map[string]time.Time)
	}

	nextHot := make(map[string]struct{}, len(r.hotFiles))
	seenDirs := make(map[string]struct{}, len(r.dirMtimes))
	unchangedDir := make(map[string]bool)
	total := 0

	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				seenDirs[path] = struct{}{}
				if !coldSweep {
					if info, ierr := d.Info(); ierr == nil {
						if prev, ok := r.dirMtimes[path]; ok && prev.Equal(info.ModTime()) {
							unchangedDir[path] = true
						}
						r.dirMtimes[path] = info.ModTime()
					}
				} else if info, ierr := d.Info(); ierr == nil {
					r.dirMtimes[path] = info.ModTime()
				}
				return nil
			}
			if !s.match(path) {
				return nil
			}

			_, isHot := r.hotFiles[path]
			if !coldSweep && !isHot && offsets != nil {
				if off, known := offsets[path]; known && off > 0 && unchangedDir[filepath.Dir(path)] {
					// Already indexed cold file inside an unchanged directory: skip lstat
					// until the periodic cold sweep.
					return nil
				}
			}

			if r.statHook != nil {
				r.statHook(path)
			}
			info, ierr := d.Info()
			if ierr != nil {
				return nil
			}

			recentlyModified := now.Sub(info.ModTime()) <= hotWindow
			if offsets != nil {
				if offset, ok := offsets[path]; ok && info.Size() == offset {
					if recentlyModified {
						nextHot[path] = struct{}{}
					}
					return nil
				}
			}

			n, serr := s.scanFile(path, false, offsets)
			if serr != nil {
				return nil
			}
			total += n
			if recentlyModified {
				nextHot[path] = struct{}{}
			}
			return nil
		})
		if err != nil {
			return total, err
		}
	}

	r.hotFiles = nextHot
	for d := range r.dirMtimes {
		if _, ok := seenDirs[d]; !ok {
			delete(r.dirMtimes, d)
		}
	}
	return total, nil
}

func (r *Runner) scanHotFiles(ctx context.Context, s *Scanner, dirs []string, offsets map[string]int64, hotWindow time.Duration, now time.Time) (int, error) {
	if r.hotFiles == nil {
		return s.ScanKnownFiles(dirs)
	}
	total := 0
	for path := range r.hotFiles {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if !s.match(path) || !underDirs(path, dirs) {
			delete(r.hotFiles, path)
			continue
		}
		if r.statHook != nil {
			r.statHook(path)
		}
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				delete(r.hotFiles, path)
			}
			continue
		}
		offset, err := s.offsetFor(offsets, path)
		if err != nil {
			continue
		}
		if info.Size() == offset {
			if now.Sub(info.ModTime()) > hotWindow {
				delete(r.hotFiles, path)
			}
			continue
		}
		n, _ := s.scanFile(path, false, offsets)
		total += n
	}
	return total, nil
}
