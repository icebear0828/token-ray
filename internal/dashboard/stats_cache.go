package dashboard

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"ai-flight-dashboard/internal/model"
)

var cacheGzipPool = sync.Pool{
	New: func() any {
		gw, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return gw
	},
}

func compressGzipBytes(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw := cacheGzipPool.Get().(*gzip.Writer)
	gw.Reset(&buf)
	_, werr := gw.Write(raw)
	cerr := gw.Close()
	gw.Reset(io.Discard)
	cacheGzipPool.Put(gw)
	if werr != nil {
		return nil, werr
	}
	if cerr != nil {
		return nil, cerr
	}
	return buf.Bytes(), nil
}

type StatsCacheKey struct {
	DeviceID string
	Source   string
	Period   string
	Detail   string
	IsPaused bool
}

type sharedStatsKey struct {
	DeviceID string
	Source   string
}

type sharedStatsValue struct {
	Periods   []model.PeriodCost
	ToolShare []model.ToolShareBucket
}

type sharedStatsEntry struct {
	value     sharedStatsValue
	expiresAt time.Time
}

type sharedStatsFlight struct {
	done  chan struct{}
	gen   uint64
	value sharedStatsValue
	err   error
}

type devicesCacheEntry struct {
	valid     bool
	devices   []model.DeviceInfo
	expiresAt time.Time
}

type devicesCacheFlight struct {
	done    chan struct{}
	gen     uint64
	devices []model.DeviceInfo
	err     error
}

type deviceSummariesCacheEntry struct {
	valid     bool
	jsonBytes []byte
	gzipBytes []byte
	etag      string
	expiresAt time.Time
}

type deviceSummariesCacheFlight struct {
	done      chan struct{}
	gen       uint64
	jsonBytes []byte
	etag      string
	err       error
}

type StatsCache struct {
	ttl                   time.Duration
	now                   func() time.Time
	mu                    sync.Mutex
	generation            uint64
	entries               map[StatsCacheKey]statsCacheEntry
	flights               map[StatsCacheKey]*statsCacheFlight
	sharedEntries         map[sharedStatsKey]sharedStatsEntry
	sharedFlights         map[sharedStatsKey]*sharedStatsFlight
	devicesEntry          devicesCacheEntry
	devicesFlight         *devicesCacheFlight
	deviceSummariesEntry  deviceSummariesCacheEntry
	deviceSummariesFlight *deviceSummariesCacheFlight
}

type statsCacheEntry struct {
	stats     *model.StatsResponse
	jsonBytes []byte
	gzipBytes []byte
	etag      string
	expiresAt time.Time
}

type statsCacheFlight struct {
	done      chan struct{}
	gen       uint64
	stats     *model.StatsResponse
	jsonBytes []byte
	etag      string
	err       error
}

func NewStatsCache(ttl time.Duration) *StatsCache {
	return NewStatsCacheWithClock(ttl, time.Now)
}

func NewStatsCacheWithClock(ttl time.Duration, now func() time.Time) *StatsCache {
	return &StatsCache{
		ttl:           ttl,
		now:           now,
		entries:       make(map[StatsCacheKey]statsCacheEntry),
		flights:       make(map[StatsCacheKey]*statsCacheFlight),
		sharedEntries: make(map[sharedStatsKey]sharedStatsEntry),
		sharedFlights: make(map[sharedStatsKey]*sharedStatsFlight),
	}
}

func (c *StatsCache) Get(key StatsCacheKey, build func() (*model.StatsResponse, error)) (*model.StatsResponse, error) {
	if c == nil || c.ttl <= 0 {
		stats, err := build()
		return cloneStatsResponse(stats), err
	}

	now := c.now()
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && now.Before(entry.expiresAt) {
		stats := cloneStatsResponse(entry.stats)
		c.mu.Unlock()
		return stats, nil
	}
	if flight, ok := c.flights[key]; ok {
		c.mu.Unlock()
		<-flight.done
		return cloneStatsResponse(flight.stats), flight.err
	}
	flight := &statsCacheFlight{done: make(chan struct{}), gen: c.generation}
	c.flights[key] = flight
	c.mu.Unlock()

	stats, err := build()
	cloned := cloneStatsResponse(stats)

	c.mu.Lock()
	if err == nil && c.generation == flight.gen {
		c.entries[key] = statsCacheEntry{
			stats:     cloneStatsResponse(cloned),
			expiresAt: c.now().Add(c.ttl),
		}
	}
	flight.stats = cloned
	flight.err = err
	delete(c.flights, key)
	close(flight.done)
	c.mu.Unlock()

	return cloneStatsResponse(cloned), err
}

// GetJSON returns cached immutable marshaled JSON bytes and a quoted strong
// ETag for key, building and coalescing concurrent misses. Callers must not
// modify the returned byte slice.
func (c *StatsCache) GetJSON(key StatsCacheKey, build func() (*model.StatsResponse, error)) ([]byte, string, error) {
	if c == nil || c.ttl <= 0 {
		stats, err := build()
		if err != nil {
			return nil, "", err
		}
		return marshalStatsJSON(stats)
	}

	now := c.now()
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && now.Before(entry.expiresAt) {
		if len(entry.jsonBytes) > 0 {
			raw, etag := entry.jsonBytes, entry.etag
			c.mu.Unlock()
			return raw, etag, nil
		}
		// Warm struct populated by Get(); marshal once outside lock and backfill.
		cachedStats := entry.stats
		gen := c.generation
		c.mu.Unlock()
		raw, etag, err := marshalStatsJSON(cachedStats)
		if err != nil {
			return nil, "", err
		}
		c.mu.Lock()
		if c.generation == gen {
			if cur, stillThere := c.entries[key]; stillThere && len(cur.jsonBytes) == 0 {
				cur.jsonBytes = raw
				cur.etag = etag
				c.entries[key] = cur
			}
		}
		c.mu.Unlock()
		return raw, etag, nil
	}
	if flight, ok := c.flights[key]; ok {
		c.mu.Unlock()
		<-flight.done
		if flight.err != nil {
			return nil, "", flight.err
		}
		if len(flight.jsonBytes) > 0 {
			return flight.jsonBytes, flight.etag, nil
		}
		return marshalStatsJSON(flight.stats)
	}
	flight := &statsCacheFlight{done: make(chan struct{}), gen: c.generation}
	c.flights[key] = flight
	c.mu.Unlock()

	stats, err := build()
	var raw []byte
	var etag string
	if err == nil {
		raw, etag, err = marshalStatsJSON(stats)
	}

	c.mu.Lock()
	if err == nil && c.generation == flight.gen {
		c.entries[key] = statsCacheEntry{
			stats:     stats,
			jsonBytes: raw,
			etag:      etag,
			expiresAt: c.now().Add(c.ttl),
		}
	}
	flight.stats = stats
	flight.jsonBytes = raw
	flight.etag = etag
	flight.err = err
	delete(c.flights, key)
	close(flight.done)
	c.mu.Unlock()

	if err != nil {
		return nil, "", err
	}
	return raw, etag, nil
}

// GetGzipJSON returns cached pre-compressed gzip bytes for key matching etag,
// compressing raw once and storing it on the cache entry for subsequent gzip
// requests. Callers must not modify the returned byte slice.
func (c *StatsCache) GetGzipJSON(key StatsCacheKey, raw []byte, etag string) ([]byte, error) {
	if c == nil || c.ttl <= 0 {
		return compressGzipBytes(raw)
	}

	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && entry.etag == etag && len(entry.gzipBytes) > 0 {
		gz := entry.gzipBytes
		c.mu.Unlock()
		return gz, nil
	}
	gen := c.generation
	c.mu.Unlock()

	gz, err := compressGzipBytes(raw)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.generation == gen {
		if entry, ok := c.entries[key]; ok && entry.etag == etag && len(entry.gzipBytes) == 0 {
			entry.gzipBytes = gz
			c.entries[key] = entry
		}
	}
	c.mu.Unlock()
	return gz, nil
}

// GetDeviceSummariesJSON returns cached immutable JSON bytes and a strong ETag
// for /api/devices, coalescing concurrent misses.
func (c *StatsCache) GetDeviceSummariesJSON(build func() ([]model.DeviceSummary, error)) ([]byte, string, error) {
	if c == nil || c.ttl <= 0 {
		summaries, err := build()
		if err != nil {
			return nil, "", err
		}
		return marshalJSONWithETag(summaries)
	}

	now := c.now()
	c.mu.Lock()
	if c.deviceSummariesEntry.valid && now.Before(c.deviceSummariesEntry.expiresAt) {
		raw, etag := c.deviceSummariesEntry.jsonBytes, c.deviceSummariesEntry.etag
		c.mu.Unlock()
		return raw, etag, nil
	}
	if flight := c.deviceSummariesFlight; flight != nil {
		c.mu.Unlock()
		<-flight.done
		return flight.jsonBytes, flight.etag, flight.err
	}
	flight := &deviceSummariesCacheFlight{done: make(chan struct{}), gen: c.generation}
	c.deviceSummariesFlight = flight
	c.mu.Unlock()

	summaries, err := build()
	var raw []byte
	var etag string
	if err == nil {
		raw, etag, err = marshalJSONWithETag(summaries)
	}

	c.mu.Lock()
	if err == nil && c.generation == flight.gen {
		c.deviceSummariesEntry = deviceSummariesCacheEntry{
			valid:     true,
			jsonBytes: raw,
			etag:      etag,
			expiresAt: c.now().Add(c.ttl),
		}
	}
	flight.jsonBytes = raw
	flight.etag = etag
	flight.err = err
	if c.deviceSummariesFlight == flight {
		c.deviceSummariesFlight = nil
	}
	close(flight.done)
	c.mu.Unlock()

	if err != nil {
		return nil, "", err
	}
	return raw, etag, nil
}

// GetDeviceSummariesGzip returns cached pre-compressed gzip bytes for /api/devices.
func (c *StatsCache) GetDeviceSummariesGzip(raw []byte, etag string) ([]byte, error) {
	if c == nil || c.ttl <= 0 {
		return compressGzipBytes(raw)
	}

	c.mu.Lock()
	if c.deviceSummariesEntry.valid && c.deviceSummariesEntry.etag == etag && len(c.deviceSummariesEntry.gzipBytes) > 0 {
		gz := c.deviceSummariesEntry.gzipBytes
		c.mu.Unlock()
		return gz, nil
	}
	gen := c.generation
	c.mu.Unlock()

	gz, err := compressGzipBytes(raw)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.generation == gen && c.deviceSummariesEntry.valid && c.deviceSummariesEntry.etag == etag && len(c.deviceSummariesEntry.gzipBytes) == 0 {
		c.deviceSummariesEntry.gzipBytes = gz
	}
	c.mu.Unlock()
	return gz, nil
}

func (c *StatsCache) getOrBuildShared(key sharedStatsKey, build func() (sharedStatsValue, error)) (sharedStatsValue, error) {
	if c == nil || c.ttl <= 0 {
		val, err := build()
		return cloneSharedStatsValue(val), err
	}

	now := c.now()
	c.mu.Lock()
	if entry, ok := c.sharedEntries[key]; ok && now.Before(entry.expiresAt) {
		val := cloneSharedStatsValue(entry.value)
		c.mu.Unlock()
		return val, nil
	}
	if flight, ok := c.sharedFlights[key]; ok {
		c.mu.Unlock()
		<-flight.done
		return cloneSharedStatsValue(flight.value), flight.err
	}
	flight := &sharedStatsFlight{done: make(chan struct{}), gen: c.generation}
	c.sharedFlights[key] = flight
	c.mu.Unlock()

	val, err := build()
	cloned := cloneSharedStatsValue(val)

	c.mu.Lock()
	if err == nil && c.generation == flight.gen {
		c.sharedEntries[key] = sharedStatsEntry{
			value:     cloneSharedStatsValue(cloned),
			expiresAt: c.now().Add(c.ttl),
		}
	}
	flight.value = cloned
	flight.err = err
	delete(c.sharedFlights, key)
	close(flight.done)
	c.mu.Unlock()

	return cloneSharedStatsValue(cloned), err
}

func (c *StatsCache) getOrBuildDevices(build func() ([]model.DeviceInfo, error)) ([]model.DeviceInfo, error) {
	if c == nil || c.ttl <= 0 {
		devices, err := build()
		return append([]model.DeviceInfo(nil), devices...), err
	}

	now := c.now()
	c.mu.Lock()
	if c.devicesEntry.valid && now.Before(c.devicesEntry.expiresAt) {
		devices := append([]model.DeviceInfo(nil), c.devicesEntry.devices...)
		c.mu.Unlock()
		return devices, nil
	}
	if flight := c.devicesFlight; flight != nil {
		c.mu.Unlock()
		<-flight.done
		return append([]model.DeviceInfo(nil), flight.devices...), flight.err
	}
	flight := &devicesCacheFlight{done: make(chan struct{}), gen: c.generation}
	c.devicesFlight = flight
	c.mu.Unlock()

	devices, err := build()
	cloned := append([]model.DeviceInfo(nil), devices...)

	c.mu.Lock()
	if err == nil && c.generation == flight.gen {
		c.devicesEntry = devicesCacheEntry{
			valid:     true,
			devices:   append([]model.DeviceInfo(nil), cloned...),
			expiresAt: c.now().Add(c.ttl),
		}
	}
	flight.devices = cloned
	flight.err = err
	if c.devicesFlight == flight {
		c.devicesFlight = nil
	}
	close(flight.done)
	c.mu.Unlock()

	return append([]model.DeviceInfo(nil), cloned...), err
}

func marshalStatsJSON(stats *model.StatsResponse) ([]byte, string, error) {
	return marshalJSONWithETag(stats)
}

func marshalJSONWithETag(v any) ([]byte, string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(raw)
	var etagBuf [34]byte
	etagBuf[0] = '"'
	hex.Encode(etagBuf[1:33], sum[:16])
	etagBuf[33] = '"'
	return raw, string(etagBuf[:]), nil
}

func (c *StatsCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.entries = make(map[StatsCacheKey]statsCacheEntry)
	c.sharedEntries = make(map[sharedStatsKey]sharedStatsEntry)
	c.devicesEntry = devicesCacheEntry{}
	c.deviceSummariesEntry = deviceSummariesCacheEntry{}
}

// InvalidateUsage selectively evicts cached stats affected by new usage for
// deviceID and source while keeping unrelated device/source slices warm.
// Empty deviceID or source acts as a wildcard for that dimension.
func (c *StatsCache) InvalidateUsage(deviceID string, source string) {
	if c == nil {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	source = strings.TrimSpace(source)
	if deviceID == "" && source == "" {
		c.Clear()
		return
	}

	matchesScope := func(entryDev, entrySrc string) bool {
		devMatch := deviceID == "" || entryDev == "" || entryDev == "all" || entryDev == deviceID
		srcMatch := source == "" || entrySrc == "" || entrySrc == source
		return devMatch && srcMatch
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++

	for k := range c.entries {
		if matchesScope(k.DeviceID, k.Source) {
			delete(c.entries, k)
		}
	}
	for k := range c.sharedEntries {
		if matchesScope(k.DeviceID, k.Source) {
			delete(c.sharedEntries, k)
		}
	}
	c.deviceSummariesEntry = deviceSummariesCacheEntry{}

	// Keep the device list warm if this device is already known.
	if c.devicesEntry.valid {
		known := false
		if deviceID != "" {
			for _, d := range c.devicesEntry.devices {
				if d.ID == deviceID {
					known = true
					break
				}
			}
		}
		if !known {
			c.devicesEntry = devicesCacheEntry{}
		}
	}
}

func cloneSharedStatsValue(val sharedStatsValue) sharedStatsValue {
	return sharedStatsValue{
		Periods:   append([]model.PeriodCost(nil), val.Periods...),
		ToolShare: append([]model.ToolShareBucket(nil), val.ToolShare...),
	}
}

func cloneStatsResponse(stats *model.StatsResponse) *model.StatsResponse {
	if stats == nil {
		return nil
	}
	clone := *stats
	clone.Periods = append([]model.PeriodCost(nil), stats.Periods...)
	clone.Charts = model.StatsCharts{
		Granularity:     stats.Charts.Granularity,
		DailyCosts:      append([]model.DailyCostBucket(nil), stats.Charts.DailyCosts...),
		CalendarHeatmap: append([]model.CalendarHeatmapBucket(nil), stats.Charts.CalendarHeatmap...),
		ToolShare:       append([]model.ToolShareBucket(nil), stats.Charts.ToolShare...),
	}
	clone.Devices = append([]model.DeviceInfo(nil), stats.Devices...)
	clone.Projects = append([]model.ProjectStat(nil), stats.Projects...)
	clone.Sources = make([]model.SourceStats, len(stats.Sources))
	for i, source := range stats.Sources {
		clone.Sources[i] = source
		clone.Sources[i].Models = make([]model.ModelStats, len(source.Models))
		for j, m := range source.Models {
			clone.Sources[i].Models[j] = m
			if len(m.Variants) > 0 {
				clone.Sources[i].Models[j].Variants = append([]model.ModelVariant(nil), m.Variants...)
			}
		}
	}
	return &clone
}
