package dashboard_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"ai-flight-dashboard/internal/dashboard"
	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/testutil"
)

func TestStatsCacheReusesFreshValueAndReturnsCopies(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(2*time.Second, func() time.Time { return now })
	key := dashboard.StatsCacheKey{DeviceID: "all", Source: "Codex", IsPaused: false}

	builds := 0
	build := func() (*model.StatsResponse, error) {
		builds++
		return &model.StatsResponse{
			Periods: []model.PeriodCost{{Label: "ALL", InputTokens: builds}},
			Charts: model.StatsCharts{
				DailyCosts:      []model.DailyCostBucket{{Date: "2026-06-08", Cost: 1.25}},
				CalendarHeatmap: []model.CalendarHeatmapBucket{{Date: "2026-06-08", Tokens: 1050}},
				ToolShare:       []model.ToolShareBucket{{Source: "Codex", Tokens: 1050}},
			},
			Sources: []model.SourceStats{{
				Name: "Codex",
				Models: []model.ModelStats{{
					Model: "gpt-5.5",
					Variants: []model.ModelVariant{{
						RawModel:  "gpt-5.5-raw",
						ModelEnum: "MODEL_PLACEHOLDER_M1",
						Events:    1,
					}},
				}},
			}},
			Devices:  []model.DeviceInfo{{ID: "local", DisplayName: "local"}},
			Projects: []model.ProjectStat{{Project: "token"}},
			IsPaused: key.IsPaused,
		}, nil
	}

	first, err := cache.Get(key, build)
	if err != nil {
		t.Fatal(err)
	}
	first.Periods[0].Label = "mutated"
	first.Charts.DailyCosts[0].Date = "mutated"
	first.Charts.CalendarHeatmap[0].Date = "mutated"
	first.Charts.ToolShare[0].Source = "mutated"
	first.Sources[0].Models[0].Model = "mutated"
	first.Sources[0].Models[0].Variants[0].RawModel = "mutated"

	second, err := cache.Get(key, build)
	if err != nil {
		t.Fatal(err)
	}

	if builds != 1 {
		t.Fatalf("expected one build within TTL, got %d", builds)
	}
	if second.Periods[0].Label != "ALL" || second.Sources[0].Models[0].Model != "gpt-5.5" || second.Sources[0].Models[0].Variants[0].RawModel != "gpt-5.5-raw" || second.Charts.DailyCosts[0].Date != "2026-06-08" || second.Charts.CalendarHeatmap[0].Date != "2026-06-08" || second.Charts.ToolShare[0].Source != "Codex" {
		t.Fatalf("expected cached copies to be isolated from caller mutation, got %+v", second)
	}
}

func TestStatsCacheExpiresAndKeysByFilter(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(2*time.Second, func() time.Time { return now })
	key := dashboard.StatsCacheKey{DeviceID: "all", Source: "Codex"}

	builds := 0
	build := func() (*model.StatsResponse, error) {
		builds++
		return &model.StatsResponse{Periods: []model.PeriodCost{{Label: "ALL", InputTokens: builds}}}, nil
	}

	if _, err := cache.Get(key, build); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Get(dashboard.StatsCacheKey{DeviceID: "all", Source: "Claude Code"}, build); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	third, err := cache.Get(key, build)
	if err != nil {
		t.Fatal(err)
	}

	if builds != 3 {
		t.Fatalf("expected separate filter and TTL expiry to rebuild, got %d builds", builds)
	}
	if third.Periods[0].InputTokens != 3 {
		t.Fatalf("expected expired key to rebuild third value, got %+v", third.Periods[0])
	}
}

func TestStatsCacheCoalescesConcurrentBuilds(t *testing.T) {
	cache := dashboard.NewStatsCache(2 * time.Second)
	key := dashboard.StatsCacheKey{DeviceID: "all", Source: "Codex"}

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	builds := 0
	build := func() (*model.StatsResponse, error) {
		builds++
		once.Do(func() { close(started) })
		<-release
		return &model.StatsResponse{Periods: []model.PeriodCost{{Label: "ALL", InputTokens: 42}}}, nil
	}

	const callers = 5
	var wg sync.WaitGroup
	wg.Add(callers)
	errs := make(chan error, callers)
	results := make(chan *model.StatsResponse, callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			stats, err := cache.Get(key, build)
			if err != nil {
				errs <- err
				return
			}
			results <- stats
		}()
	}

	<-started
	close(release)
	wg.Wait()
	close(errs)
	close(results)

	for err := range errs {
		t.Fatal(err)
	}
	if builds != 1 {
		t.Fatalf("expected one coalesced build, got %d", builds)
	}
	for stats := range results {
		if stats.Periods[0].InputTokens != 42 {
			t.Fatalf("unexpected cached stats: %+v", stats)
		}
	}
}

func TestStatsCacheGetJSONCachesBytesAndETag(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(2*time.Second, func() time.Time { return now })
	key := dashboard.StatsCacheKey{DeviceID: "all", Source: "Codex", Period: "30d", Detail: "summary"}

	builds := 0
	build := func() (*model.StatsResponse, error) {
		builds++
		return &model.StatsResponse{
			Periods: []model.PeriodCost{{Label: "ALL", InputTokens: builds * 100}},
			Sources: []model.SourceStats{{Name: "Codex", TotalInput: builds * 100}},
		}, nil
	}

	raw1, etag1, err := cache.GetJSON(key, build)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(etag1, `"`) || !strings.HasSuffix(etag1, `"`) || len(etag1) < 10 {
		t.Fatalf("expected quoted strong ETag, got %q", etag1)
	}

	var decoded model.StatsResponse
	if err := json.Unmarshal(raw1, &decoded); err != nil {
		t.Fatalf("unmarshal cached json: %v", err)
	}
	if len(decoded.Periods) != 1 || decoded.Periods[0].InputTokens != 100 {
		t.Fatalf("unexpected decoded payload: %+v", decoded)
	}

	raw2, etag2, err := cache.GetJSON(key, build)
	if err != nil {
		t.Fatal(err)
	}
	if builds != 1 {
		t.Fatalf("expected one build within TTL, got %d", builds)
	}
	if etag2 != etag1 {
		t.Fatalf("expected identical ETag on cache hit, got %q vs %q", etag2, etag1)
	}
	if unsafe.SliceData(raw1) != unsafe.SliceData(raw2) {
		t.Fatal("expected GetJSON cache hit to reuse immutable backing slice without re-marshal")
	}

	// Struct Get() on the same warm key should also hit without rebuilding.
	structCopy, err := cache.Get(key, build)
	if err != nil {
		t.Fatal(err)
	}
	if builds != 1 || structCopy.Periods[0].InputTokens != 100 {
		t.Fatalf("expected Get() to reuse warm entry, builds=%d stats=%+v", builds, structCopy)
	}

	// Advancing past TTL triggers rebuild and produces a new ETag.
	now = now.Add(3 * time.Second)
	raw3, etag3, err := cache.GetJSON(key, build)
	if err != nil {
		t.Fatal(err)
	}
	if builds != 2 {
		t.Fatalf("expected rebuild after TTL expiry, got %d", builds)
	}
	if etag3 == etag1 {
		t.Fatalf("expected new ETag after payload change, still got %q", etag3)
	}
	if err := json.Unmarshal(raw3, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Periods[0].InputTokens != 200 {
		t.Fatalf("expected rebuilt payload 200, got %+v", decoded)
	}

	// Clear() invalidates cached JSON too.
	cache.Clear()
	_, _, err = cache.GetJSON(key, build)
	if err != nil {
		t.Fatal(err)
	}
	if builds != 3 {
		t.Fatalf("expected rebuild after Clear(), got %d", builds)
	}
}

func TestStatsCacheGetJSONCoalescesConcurrentBuilds(t *testing.T) {
	cache := dashboard.NewStatsCache(2 * time.Second)
	key := dashboard.StatsCacheKey{DeviceID: "all", Period: "7d"}

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	builds := 0
	build := func() (*model.StatsResponse, error) {
		builds++
		once.Do(func() { close(started) })
		<-release
		return &model.StatsResponse{Periods: []model.PeriodCost{{Label: "7d", InputTokens: 77}}}, nil
	}

	const callers = 6
	var wg sync.WaitGroup
	wg.Add(callers)
	type result struct {
		raw  []byte
		etag string
		err  error
	}
	results := make(chan result, callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			raw, etag, err := cache.GetJSON(key, build)
			results <- result{raw: raw, etag: etag, err: err}
		}()
	}

	<-started
	close(release)
	wg.Wait()
	close(results)

	if builds != 1 {
		t.Fatalf("expected 1 coalesced build, got %d", builds)
	}
	var firstRaw []byte
	var firstETag string
	for res := range results {
		if res.err != nil {
			t.Fatal(res.err)
		}
		if firstRaw == nil {
			firstRaw = res.raw
			firstETag = res.etag
			continue
		}
		if res.etag != firstETag || unsafe.SliceData(res.raw) != unsafe.SliceData(firstRaw) {
			t.Fatalf("expected all concurrent callers to share marshaled bytes and ETag")
		}
	}
}

func TestStatsCacheReusesPeriodInvariantSlicesAcrossPeriods(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(30*time.Second, func() time.Time { return now })

	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	ts := time.Now().UTC().Add(-2 * time.Hour)
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Claude Code", Model: "claude-opus-4-7", InputTokens: 1000, OutputTokens: 100, UUID: "inv-1"},
		2.00, ts, "/a.jsonl", "dev1",
	); err != nil {
		t.Fatal(err)
	}

	// First call warms period-invariant sub-cache (periods, 30d tool_share, devices) for ("all", "").
	s30d, err := dashboard.BuildStatsSummaryWithCache(cache, database, calc, "all", "", "30d", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(s30d.Periods) != 8 || len(s30d.Devices) != 1 || len(s30d.Charts.CalendarHeatmap) != 30 {
		t.Fatalf("unexpected 30d summary: periods=%d devices=%d heatmap=%d", len(s30d.Periods), len(s30d.Devices), len(s30d.Charts.CalendarHeatmap))
	}

	// Mutate returned slices to ensure isolation from cached copies.
	s30d.Periods[0].Label = "MUTATED"
	s30d.Devices[0].DisplayName = "MUTATED"
	s30d.Charts.ToolShare[0].Source = "MUTATED"
	s30d.Charts.CalendarHeatmap[0].Date = "MUTATED"

	// Insert a new row on a new device WITHOUT clearing cache: switching period 30d -> 7d -> 24h -> ALL
	// must reuse the cached period-invariant slices (periods/tool_share/devices) while
	// still building period-specific daily_costs, calendar_heatmap, & sources for each period.
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Codex", Model: "gpt-5.5", InputTokens: 500, OutputTokens: 50, UUID: "inv-2"},
		1.00, ts, "/b.jsonl", "dev2",
	); err != nil {
		t.Fatal(err)
	}

	wantHeatmapLen := map[string]int{
		"7d":  7,
		"24h": 2,
	}
	for _, period := range []string{"7d", "24h", "ALL"} {
		resp, err := dashboard.BuildStatsSummaryWithCache(cache, database, calc, "all", "", period, false)
		if err != nil {
			t.Fatalf("BuildStatsSummaryWithCache(%s): %v", period, err)
		}
		if resp.Periods[0].Label == "MUTATED" || resp.Devices[0].DisplayName == "MUTATED" || resp.Charts.ToolShare[0].Source == "MUTATED" {
			t.Fatalf("period %s returned mutated cached slice", period)
		}
		// Cached period-invariant devices still has 1 device (dev1) because Clear() wasn't called yet.
		if len(resp.Devices) != 1 || resp.Devices[0].ID != "dev1" {
			t.Fatalf("expected period %s to reuse cached devices [dev1], got %+v", period, resp.Devices)
		}
		// Cached period-invariant tool_share still has 1 source (Claude Code) because Clear() wasn't called yet.
		if len(resp.Charts.ToolShare) != 1 || resp.Charts.ToolShare[0].Source != "Claude Code" {
			t.Fatalf("expected period %s to reuse cached tool_share [Claude Code], got %+v", period, resp.Charts.ToolShare)
		}
		// Cached periods ALL still reflects $2.00 (not $3.00).
		allP := resp.Periods[len(resp.Periods)-1]
		if allP.Cost != 2.00 {
			t.Fatalf("expected period %s to reuse cached periods (ALL=$2.00), got %+v", period, allP)
		}
		// CalendarHeatmap is period-scoped (NOT stuck at 30 days from sharedStatsValue).
		if want, ok := wantHeatmapLen[period]; ok {
			if len(resp.Charts.CalendarHeatmap) != want {
				t.Fatalf("expected period %s heatmap len=%d, got %d", period, want, len(resp.Charts.CalendarHeatmap))
			}
		} else if len(resp.Charts.CalendarHeatmap) > 2 {
			t.Fatalf("expected ALL heatmap for 2h-old records to span 1-2 days, got %d", len(resp.Charts.CalendarHeatmap))
		}
	}

	// Clear() must invalidate period-invariant sub-caches immediately so dev2 & $3.00 appear.
	cache.Clear()
	afterClear, err := dashboard.BuildStatsSummaryWithCache(cache, database, calc, "all", "", "24h", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterClear.Devices) != 2 {
		t.Fatalf("expected 2 devices after Clear(), got %+v", afterClear.Devices)
	}
	if allP := afterClear.Periods[len(afterClear.Periods)-1]; allP.Cost != 3.00 {
		t.Fatalf("expected ALL cost $3.00 after Clear(), got %+v", allP)
	}

	// TTL expiry must also invalidate period-invariant sub-caches.
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Gemini CLI", Model: "gemini-2.5-pro", InputTokens: 200, OutputTokens: 20, UUID: "inv-3"},
		0.50, ts, "/c.jsonl", "dev3",
	); err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	afterTTL, err := dashboard.BuildStatsSummaryWithCache(cache, database, calc, "all", "", "7d", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterTTL.Devices) != 3 {
		t.Fatalf("expected 3 devices after TTL expiry, got %+v", afterTTL.Devices)
	}
}

func TestStatsCacheCachesPeriodScopedCalendarHeatmapPerKey(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(30*time.Second, func() time.Time { return now })

	database := testutil.NewTestDB(t)
	defer database.Close()
	calc := testutil.NewTestCalc(t)

	ts := time.Now().UTC().Add(-2 * time.Hour)
	if err := database.InsertUsageWithTime(
		model.TokenUsage{Source: "Codex", Model: "gpt-5.5", InputTokens: 1000, OutputTokens: 100, UUID: "hm-1"},
		1.00, ts, "/a.jsonl", "dev1",
	); err != nil {
		t.Fatal(err)
	}

	getFor := func(period, detail string) (*model.StatsResponse, int) {
		builds := 0
		resp, err := cache.Get(dashboard.StatsCacheKey{
			DeviceID: "dev1",
			Source:   "Codex",
			Period:   period,
			Detail:   detail,
		}, func() (*model.StatsResponse, error) {
			builds++
			if detail == "summary" {
				return dashboard.BuildStatsSummaryWithCache(cache, database, calc, "dev1", "Codex", period, false)
			}
			return dashboard.BuildStatsWithCache(cache, database, calc, "dev1", "Codex", period, false)
		})
		if err != nil {
			t.Fatal(err)
		}
		return resp, builds
	}

	r7d, b1 := getFor("7d", "summary")
	r30d, b2 := getFor("30d", "summary")
	r3mo, b3 := getFor("3mo", "full")
	if b1 != 1 || b2 != 1 || b3 != 1 {
		t.Fatalf("expected initial misses for distinct keys, got builds=(%d,%d,%d)", b1, b2, b3)
	}
	if len(r7d.Charts.CalendarHeatmap) != 7 || len(r30d.Charts.CalendarHeatmap) != 30 || len(r3mo.Charts.CalendarHeatmap) != 90 {
		t.Fatalf("unexpected period-scoped heatmap lengths: 7d=%d 30d=%d 3mo=%d",
			len(r7d.Charts.CalendarHeatmap), len(r30d.Charts.CalendarHeatmap), len(r3mo.Charts.CalendarHeatmap))
	}

	// Mutating returned heatmap must not corrupt cached entry.
	r7d.Charts.CalendarHeatmap[0].Date = "MUTATED"
	r7dAgain, bHit := getFor("7d", "summary")
	if bHit != 0 {
		t.Fatalf("expected cache hit for 7d summary, got %d builds", bHit)
	}
	if len(r7dAgain.Charts.CalendarHeatmap) != 7 || r7dAgain.Charts.CalendarHeatmap[0].Date == "MUTATED" {
		t.Fatalf("expected isolated 7d heatmap cache hit, got %+v", r7dAgain.Charts.CalendarHeatmap[0])
	}
}

func TestStatsCachePrecompressedGzipAndSelectiveInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(30*time.Second, func() time.Time { return now })

	kAgyLocal := dashboard.StatsCacheKey{DeviceID: "dev1", Source: "Antigravity", Period: "30d", Detail: "summary"}
	kClaudeLocal := dashboard.StatsCacheKey{DeviceID: "dev1", Source: "Claude Code", Period: "30d", Detail: "summary"}
	kAgyRemote := dashboard.StatsCacheKey{DeviceID: "dev2", Source: "Antigravity", Period: "30d", Detail: "summary"}
	kAll := dashboard.StatsCacheKey{DeviceID: "all", Source: "", Period: "30d", Detail: "summary"}

	builds := map[dashboard.StatsCacheKey]int{}
	makeBuilder := func(k dashboard.StatsCacheKey) func() (*model.StatsResponse, error) {
		return func() (*model.StatsResponse, error) {
			builds[k]++
			return &model.StatsResponse{
				Periods: []model.PeriodCost{{Label: k.Period, InputTokens: builds[k]}},
			}, nil
		}
	}

	raw, etag, err := cache.GetJSON(kAgyLocal, makeBuilder(kAgyLocal))
	if err != nil {
		t.Fatal(err)
	}
	gz1, err := cache.GetGzipJSON(kAgyLocal, raw, etag)
	if err != nil {
		t.Fatal(err)
	}
	gz2, err := cache.GetGzipJSON(kAgyLocal, raw, etag)
	if err != nil {
		t.Fatal(err)
	}
	if unsafe.SliceData(gz1) != unsafe.SliceData(gz2) {
		t.Fatal("expected GetGzipJSON to reuse cached pre-compressed byte slice")
	}
	gr, err := gzip.NewReader(bytes.NewReader(gz1))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !bytes.Equal(decoded, raw) {
		t.Fatalf("gunzipped bytes did not match raw JSON: err=%v", err)
	}

	// Warm unrelated scopes and global scope.
	if _, _, err := cache.GetJSON(kClaudeLocal, makeBuilder(kClaudeLocal)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.GetJSON(kAgyRemote, makeBuilder(kAgyRemote)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.GetJSON(kAll, makeBuilder(kAll)); err != nil {
		t.Fatal(err)
	}

	// Invalidate ONLY dev1 + Antigravity: must evict kAgyLocal and kAll,
	// while keeping kClaudeLocal and kAgyRemote warm.
	cache.InvalidateUsage("dev1", "Antigravity")

	for _, k := range []dashboard.StatsCacheKey{kAgyLocal, kClaudeLocal, kAgyRemote, kAll} {
		if _, _, err := cache.GetJSON(k, makeBuilder(k)); err != nil {
			t.Fatal(err)
		}
	}
	if builds[kAgyLocal] != 2 {
		t.Fatalf("expected kAgyLocal invalidated (2 builds), got %d", builds[kAgyLocal])
	}
	if builds[kAll] != 2 {
		t.Fatalf("expected kAll invalidated (2 builds), got %d", builds[kAll])
	}
	if builds[kClaudeLocal] != 1 {
		t.Fatalf("expected unrelated source kClaudeLocal to stay warm (1 build), got %d", builds[kClaudeLocal])
	}
	if builds[kAgyRemote] != 1 {
		t.Fatalf("expected unrelated device kAgyRemote to stay warm (1 build), got %d", builds[kAgyRemote])
	}
}

func TestStatsCacheDeviceSummariesCachesAndInvalidates(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cache := dashboard.NewStatsCacheWithClock(30*time.Second, func() time.Time { return now })

	calls := 0
	build := func() ([]model.DeviceSummary, error) {
		calls++
		return []model.DeviceSummary{{ID: "dev1", DisplayName: "Dev 1", Events: calls}}, nil
	}

	raw1, etag1, err := cache.GetDeviceSummariesJSON(build)
	if err != nil {
		t.Fatal(err)
	}
	raw2, etag2, err := cache.GetDeviceSummariesJSON(build)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || etag1 != etag2 || !bytes.Equal(raw1, raw2) {
		t.Fatalf("expected cached device summaries: calls=%d etag1=%q etag2=%q", calls, etag1, etag2)
	}
	gz1, err := cache.GetDeviceSummariesGzip(raw1, etag1)
	if err != nil {
		t.Fatal(err)
	}
	gz2, err := cache.GetDeviceSummariesGzip(raw1, etag1)
	if err != nil || unsafe.SliceData(gz1) != unsafe.SliceData(gz2) {
		t.Fatalf("expected cached gzip device summaries, err=%v", err)
	}

	cache.InvalidateUsage("dev1", "Antigravity")
	_, etag3, err := cache.GetDeviceSummariesJSON(build)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || etag3 == etag1 {
		t.Fatalf("expected InvalidateUsage to refresh device summaries: calls=%d etag1=%q etag3=%q", calls, etag1, etag3)
	}
}

