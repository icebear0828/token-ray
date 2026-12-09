package agyscanner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"ai-flight-dashboard/internal/antigravity"
	"ai-flight-dashboard/internal/calculator"
	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/watcher"
)

const (
	transcriptOffsetPrefix  = "agy:transcript:"
	defaultModelName        = "gemini-3.8-flash"
	defaultHotWindow        = 24 * time.Hour
	defaultConvFullInterval = 5 * time.Minute
)

type trajectoryCacheKey struct {
	port      int
	cascadeID string
}

type trajectoryCacheEntry struct {
	stepCount   int
	status      string
	gmCount     int64
	lastFetched time.Time
}

type Scanner struct {
	sink             source.Sink
	ConversationsDir string
	LogDir           string
	HistPath         string
	BrainDir         string
	SettingsPath     string
	HotWindow        time.Duration
	ConvFullInterval time.Duration

	mu              sync.Mutex
	lastFull        time.Time
	fullInterval    time.Duration
	convDBCache     map[string]convDBCacheEntry
	convDBOpenHook  func(path string) // optional hook for tests
	convReadDirHook func()            // optional hook for tests
	convHot         map[string]struct{}
	convAllIDs      map[string]struct{}
	convDirMtime    time.Time
	convDirLoaded   bool
	lastConvFull    time.Time
	hotTranscripts  map[string]struct{}
	offsetsCache    map[string]int64
	offsetsVer      uint64
	hasOffsetsVer   bool
	trajectories    map[trajectoryCacheKey]trajectoryCacheEntry

	metaMu        sync.Mutex
	workspaces    map[string]string
	histSig       fileSignature
	histValid     bool
	defaultModel  string
	settingsSig   fileSignature
	settingsValid bool
}

// fileSignature identifies a metadata file's on-disk state so it is only
// re-read after it changes.
type fileSignature struct {
	modTime time.Time
	size    int64
}

func New(sink source.Sink) *Scanner {
	home, _ := os.UserHomeDir()
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	return &Scanner{
		sink:             sink,
		ConversationsDir: filepath.Join(base, "conversations"),
		LogDir:           filepath.Join(base, "log"),
		HistPath:         filepath.Join(base, "history.jsonl"),
		BrainDir:         filepath.Join(base, "brain"),
		SettingsPath:     filepath.Join(base, "settings.json"),
		fullInterval:     time.Minute,
	}
}

// SetSink updates the target sink so a long-lived Scanner remains attached to
// the active sink instance when callers pass a new one into Scan.
func (s *Scanner) SetSink(sink source.Sink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sink != sink {
		s.sink = sink
		s.hasOffsetsVer = false
		s.offsetsCache = nil
	}
}

func (s *Scanner) Scan() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	offsets, hasOffsets := s.allOffsets()

	total := 0
	convDBIDs, n, err := s.scanConvDBsWithOffsets(offsets, hasOffsets)
	if err == nil {
		total += n
	}

	if n, err := s.scanTranscriptsWithOffsets(offsets, hasOffsets, convDBIDs, false); err == nil {
		total += n
	}
	s.syncOffsetVersion()

	return total, nil
}

func (s *Scanner) scanPortTrajectories(port int, workspaces map[string]string, offsets map[string]int64) (int, error) {
	summaries, err := getAllTrajectories(port)
	if err != nil {
		return 0, err
	}

	// Prune cache entries for conversations no longer served by this port.
	for k := range s.trajectories {
		if k.port == port {
			if _, ok := summaries[k.cascadeID]; !ok {
				delete(s.trajectories, k)
			}
		}
	}

	now := time.Now()
	interval := s.effectiveFullInterval()
	total := 0

	for cascadeID, summary := range summaries {
		offsetKey := "agy:" + cascadeID + ":gmCount"
		lastCount, err := s.offsetFor(offsets, offsetKey)
		if err != nil {
			lastCount = 0
		}

		key := trajectoryCacheKey{port: port, cascadeID: cascadeID}
		if s.shouldSkipTrajectory(key, summary, lastCount, now, interval) {
			continue
		}

		n, gmCount, err := s.scanTrajectoryWithOffset(port, cascadeID, lastCount, workspaces, offsets)
		if err != nil {
			continue
		}
		if s.trajectories == nil {
			s.trajectories = make(map[trajectoryCacheKey]trajectoryCacheEntry)
		}
		s.trajectories[key] = trajectoryCacheEntry{
			stepCount:   summary.StepCount,
			status:      summary.Status,
			gmCount:     gmCount,
			lastFetched: now,
		}
		total += n
	}
	return total, nil
}

func (s *Scanner) shouldSkipTrajectory(key trajectoryCacheKey, summary TrajectorySummary, lastCount int64, now time.Time, interval time.Duration) bool {
	cached, ok := s.trajectories[key]
	if !ok {
		return false
	}
	// If persisted offset dropped below our last observed gmCount (e.g. DB reset
	// or switched sink), never skip.
	if lastCount < cached.gmCount {
		return false
	}
	if summary.StepCount > 0 {
		if cached.stepCount != summary.StepCount || cached.status != summary.Status {
			return false
		}
		if lastCount > 0 {
			return true
		}
		// Idle conversation with 0 generator metadata: throttle full refetch.
		return cached.gmCount == 0 && now.Sub(cached.lastFetched) < interval
	}
	// Server omitted StepCount (0): throttle unchanged trajectory fetches to fullInterval.
	return cached.status == summary.Status && now.Sub(cached.lastFetched) < interval
}

func (s *Scanner) scanTrajectory(port int, cascadeID string, workspaces map[string]string) (int, error) {
	offsetKey := "agy:" + cascadeID + ":gmCount"
	lastCount, _ := s.sink.Offset(offsetKey)
	n, _, err := s.scanTrajectoryWithOffset(port, cascadeID, lastCount, workspaces, nil)
	return n, err
}

func (s *Scanner) scanTrajectoryWithOffset(port int, cascadeID string, lastCount int64, workspaces map[string]string, offsets map[string]int64) (int, int64, error) {
	offsetKey := "agy:" + cascadeID + ":gmCount"

	resp, err := getTrajectory(port, cascadeID)
	if err != nil {
		return 0, 0, err
	}

	gm := resp.Trajectory.GeneratorMetadata
	gmLen := int64(len(gm))
	if gmLen <= lastCount {
		return 0, gmLen, nil
	}

	project := watcher.ExtractProjectNameFromCWD(workspaces[cascadeID])
	usages := make([]model.TokenUsage, 0, len(gm)-int(lastCount))

	for i := int(lastCount); i < len(gm); i++ {
		cm := gm[i].ChatModel
		usage := cm.Usage
		input := usage.InputInt()
		output := usage.OutputInt()
		if input == 0 && output == 0 {
			continue
		}

		cached := usage.CacheReadInt()
		totalInput := input + cached
		modelName := normalizeDisplayName(cm.ModelDisplayName)
		if modelName == "" {
			modelName = normalizeResponseModel(cm.ResponseModel)
		}
		if modelName == "" {
			modelName = "unknown"
		}

		ts := parseTimestamp(cm.ChatStartMetadata.CreatedAt)
		uuid := fmt.Sprintf("agy:%s:%d", cascadeID, i)

		usages = append(usages, model.TokenUsage{
			Source:       antigravity.Source,
			Model:        modelName,
			RawModel:     cm.ResponseModel,
			Project:      project,
			InputTokens:  totalInput,
			CachedTokens: cached,
			OutputTokens: output,
			Timestamp:    ts,
			UUID:         uuid,
		})
	}

	count, err := s.emitAndSetOffset(usages, "agy://"+cascadeID, offsetKey, gmLen)
	if err != nil {
		return 0, gmLen, err
	}
	if offsets != nil {
		offsets[offsetKey] = gmLen
	}
	return count, gmLen, nil
}

func (s *Scanner) emitAndSetOffset(usages []model.TokenUsage, filePath, offsetKey string, newOffset int64) (int, error) {
	write := func(sink source.Sink) (int, error) {
		count := 0
		for _, u := range usages {
			if err := sink.Emit(u, filePath); err != nil {
				return count, err
			}
			count++
		}
		if err := sink.SetOffset(offsetKey, newOffset); err != nil {
			return count, err
		}
		return count, nil
	}

	if runner, ok := s.sink.(source.TxRunner); ok {
		var count int
		err := runner.RunInTx(func(txSink source.Sink) error {
			var err error
			count, err = write(txSink)
			return err
		})
		if err != nil {
			return 0, err
		}
		return count, nil
	}

	return write(s.sink)
}

func (s *Scanner) loadWorkspaces() map[string]string {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()

	sig, ok := readSignature(s.HistPath)
	if !ok {
		s.workspaces = nil
		s.histValid = false
		return nil
	}
	if s.histValid && s.histSig == sig {
		return s.workspaces
	}
	s.workspaces = readWorkspaces(s.HistPath)
	s.histSig = sig
	s.histValid = true
	return s.workspaces
}

func readWorkspaces(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	ws := make(map[string]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var entry struct {
			ConversationID string `json:"conversationId"`
			Workspace      string `json:"workspace"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) == nil && entry.ConversationID != "" && entry.Workspace != "" {
			ws[entry.ConversationID] = entry.Workspace
		}
	}
	return ws
}

// normalizeDisplayName converts display names to pricing table keys:
//
//	"Gemini 3.5 Flash (Low)" → "gemini-3.5-flash"
//	"Claude Sonnet 4.6 (Thinking)" → "claude-sonnet-4-6"
func normalizeDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if idx := strings.LastIndex(name, "("); idx > 0 {
		name = strings.TrimSpace(name[:idx])
	}
	lower := strings.ToLower(name)
	// Gemini keeps dots in version: "gemini-3.5-flash"
	keepDot := strings.HasPrefix(lower, "gemini")
	var b strings.Builder
	lastDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '.' && keepDot) {
			b.WriteRune(r)
			lastDash = false
		} else if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// normalizeResponseModel strips internal suffixes (e.g. "-n", "-a", "-high")
// from Google's internal model IDs so they match the pricing table entries.
func normalizeResponseModel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = calculator.NormalizeModelName(name)
	if name == "gemini-default" {
		return ""
	}
	return name
}

func parseTimestamp(s string) time.Time {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}

// ScanWithPort runs a scan against a specific port (for testing).
func (s *Scanner) ScanWithPort(port int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	offsets, _ := s.allOffsets()
	workspaces := s.loadWorkspaces()
	return s.scanPortTrajectories(port, workspaces, offsets)
}

var modelChangeRe = regexp.MustCompile(`Model Selection` + "`" + ` from (?:None|[^\s` + "`" + `]+) to ([^` + "`" + `\r\n]+)`)

type transcriptEntry struct {
	StepIndex       int    `json:"step_index"`
	Type            string `json:"type"`
	CreatedAt       string `json:"created_at"`
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
	Content         string `json:"content"`
}

func (s *Scanner) loadDefaultModel() string {
	if s.SettingsPath == "" {
		return defaultModelName
	}

	s.metaMu.Lock()
	defer s.metaMu.Unlock()

	sig, ok := readSignature(s.SettingsPath)
	if !ok {
		s.settingsValid = false
		return defaultModelName
	}
	if s.settingsValid && s.settingsSig == sig {
		return s.defaultModel
	}
	s.defaultModel = readDefaultModel(s.SettingsPath)
	s.settingsSig = sig
	s.settingsValid = true
	return s.defaultModel
}

func readDefaultModel(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return defaultModelName
	}
	var settings struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &settings); err == nil && settings.Model != "" {
		normalized := normalizeDisplayName(settings.Model)
		if normalized != "" {
			return normalized
		}
	}
	return defaultModelName
}

func readSignature(path string) (fileSignature, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return fileSignature{}, false
	}
	return fileSignature{modTime: info.ModTime(), size: info.Size()}, true
}

// ScanTranscripts scans the brain directory. It walks the directory at most
// once per fullInterval and otherwise revisits only the transcripts already
// recorded in scan_offsets. Conversations that have a corresponding .db file
// in ConversationsDir are skipped.
func (s *Scanner) ScanTranscripts() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	offsets, hasOffsets := s.allOffsets()
	return s.scanTranscriptsWithOffsets(offsets, hasOffsets, s.listConvDBIDs(), false)
}

func (s *Scanner) scanTranscriptsWithOffsets(offsets map[string]int64, hasOffsets bool, skipCascadeIDs map[string]struct{}, forceFull bool) (int, error) {
	if s.BrainDir == "" {
		return 0, nil
	}
	if _, err := os.Stat(s.BrainDir); os.IsNotExist(err) {
		return 0, nil
	}

	full := forceFull || s.shouldFullScan()
	if !hasOffsets {
		full = true
	}
	if full {
		return s.walkTranscripts(offsets, skipCascadeIDs)
	}
	return s.scanKnownTranscripts(offsets, skipCascadeIDs)
}

func (s *Scanner) walkTranscripts(offsets map[string]int64, skipCascadeIDs map[string]struct{}) (int, error) {
	entries, err := os.ReadDir(s.BrainDir)
	if err != nil {
		return 0, err
	}

	now := time.Now()
	hotWindow := s.effectiveHotWindow()
	nextHot := make(map[string]struct{})
	var workspaces map[string]string
	var defaultModel string
	metaLoaded := false
	total := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cascadeID := e.Name()
		if _, skip := skipCascadeIDs[cascadeID]; skip {
			continue
		}
		path := transcriptPath(s.BrainDir, cascadeID)
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			continue
		}
		if now.Sub(info.ModTime()) <= hotWindow {
			nextHot[cascadeID] = struct{}{}
		}
		offsetKey := transcriptOffsetPrefix + cascadeID
		lastOffset, err := s.offsetFor(offsets, offsetKey)
		if err != nil || info.Size() <= lastOffset {
			continue
		}
		if !metaLoaded {
			workspaces = s.loadWorkspaces()
			defaultModel = s.loadDefaultModel()
			metaLoaded = true
		}
		n, err := s.scanTranscriptPath(path, cascadeID, info.Size(), workspaces, defaultModel, offsets)
		if err != nil {
			continue
		}
		total += n
	}
	s.hotTranscripts = nextHot
	return total, nil
}

func (s *Scanner) scanKnownTranscripts(offsets map[string]int64, skipCascadeIDs map[string]struct{}) (int, error) {
	now := time.Now()
	hotWindow := s.effectiveHotWindow()
	var workspaces map[string]string
	var defaultModel string
	metaLoaded := false
	total := 0

	if s.hotTranscripts != nil {
		for cascadeID := range s.hotTranscripts {
			if _, skip := skipCascadeIDs[cascadeID]; skip {
				delete(s.hotTranscripts, cascadeID)
				continue
			}
			path := transcriptPath(s.BrainDir, cascadeID)
			info, err := os.Stat(path)
			if err != nil || info.Size() == 0 {
				if os.IsNotExist(err) {
					delete(s.hotTranscripts, cascadeID)
				}
				continue
			}
			offsetKey := transcriptOffsetPrefix + cascadeID
			lastOffset, err := s.offsetFor(offsets, offsetKey)
			if err != nil {
				continue
			}
			if info.Size() <= lastOffset {
				if now.Sub(info.ModTime()) > hotWindow {
					delete(s.hotTranscripts, cascadeID)
				}
				continue
			}
			if !metaLoaded {
				workspaces = s.loadWorkspaces()
				defaultModel = s.loadDefaultModel()
				metaLoaded = true
			}
			n, err := s.scanTranscriptPath(path, cascadeID, info.Size(), workspaces, defaultModel, offsets)
			if err != nil {
				continue
			}
			total += n
		}
		return total, nil
	}

	for key := range offsets {
		if !strings.HasPrefix(key, transcriptOffsetPrefix) {
			continue
		}
		cascadeID := strings.TrimPrefix(key, transcriptOffsetPrefix)
		if _, skip := skipCascadeIDs[cascadeID]; skip {
			continue
		}
		path := transcriptPath(s.BrainDir, cascadeID)
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			continue
		}
		lastOffset, err := s.offsetFor(offsets, key)
		if err != nil || info.Size() <= lastOffset {
			continue
		}
		if !metaLoaded {
			workspaces = s.loadWorkspaces()
			defaultModel = s.loadDefaultModel()
			metaLoaded = true
		}
		n, err := s.scanTranscriptPath(path, cascadeID, info.Size(), workspaces, defaultModel, offsets)
		if err != nil {
			continue
		}
		total += n
	}
	return total, nil
}

func transcriptPath(brainDir, cascadeID string) string {
	return filepath.Join(brainDir, cascadeID, ".system_generated", "logs", "transcript.jsonl")
}

func (s *Scanner) scanTranscriptPath(path, cascadeID string, size int64, workspaces map[string]string, defaultModel string, offsets map[string]int64) (int, error) {
	offsetKey := transcriptOffsetPrefix + cascadeID
	lastOffset, err := s.offsetFor(offsets, offsetKey)
	if err != nil {
		return 0, err
	}
	if size <= lastOffset {
		return 0, nil
	}

	usages, newOffset, err := parseTranscriptFile(path, cascadeID, lastOffset, defaultModel, workspaces)
	if err != nil {
		return 0, err
	}
	if newOffset <= lastOffset {
		return 0, nil
	}

	n, err := s.emitAndSetOffset(usages, path, offsetKey, newOffset)
	if err != nil {
		return 0, err
	}
	if offsets != nil {
		offsets[offsetKey] = newOffset
	}
	return n, nil
}

func (s *Scanner) effectiveFullInterval() time.Duration {
	if s.fullInterval <= 0 {
		return time.Minute
	}
	return s.fullInterval
}

func (s *Scanner) effectiveHotWindow() time.Duration {
	if s.HotWindow <= 0 {
		return defaultHotWindow
	}
	return s.HotWindow
}

func (s *Scanner) effectiveConvFullInterval() time.Duration {
	if s.ConvFullInterval <= 0 {
		return defaultConvFullInterval
	}
	return s.ConvFullInterval
}

func (s *Scanner) shouldFullScan() bool {
	interval := s.effectiveFullInterval()
	if s.lastFull.IsZero() || time.Since(s.lastFull) >= interval {
		s.lastFull = time.Now()
		return true
	}
	return false
}

func (s *Scanner) allOffsets() (map[string]int64, bool) {
	if ver, ok := s.sink.(source.OffsetVersioner); ok {
		cur := ver.OffsetVersion()
		if s.hasOffsetsVer && s.offsetsCache != nil && cur == s.offsetsVer {
			return s.offsetsCache, true
		}
		index, ok := s.sink.(source.OffsetIndex)
		if !ok {
			return nil, false
		}
		offsets, err := index.AllOffsets()
		if err != nil {
			return nil, false
		}
		s.offsetsCache = offsets
		s.offsetsVer = cur
		s.hasOffsetsVer = true
		return offsets, true
	}

	index, ok := s.sink.(source.OffsetIndex)
	if !ok {
		return nil, false
	}
	offsets, err := index.AllOffsets()
	if err != nil {
		return nil, false
	}
	return offsets, true
}

func (s *Scanner) syncOffsetVersion() {
	if ver, ok := s.sink.(source.OffsetVersioner); ok && s.offsetsCache != nil {
		s.offsetsVer = ver.OffsetVersion()
		s.hasOffsetsVer = true
	}
}

func (s *Scanner) offsetFor(offsets map[string]int64, key string) (int64, error) {
	if offsets != nil {
		return offsets[key], nil
	}
	return s.sink.Offset(key)
}

func parseTranscriptFile(path, cascadeID string, fromOffset int64, defaultModel string, workspaces map[string]string) ([]model.TokenUsage, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fromOffset, err
	}
	defer f.Close()

	if fromOffset > 0 {
		if _, err := f.Seek(fromOffset, io.SeekStart); err != nil {
			return nil, fromOffset, err
		}
	}

	project := watcher.ExtractProjectNameFromCWD(workspaces[cascadeID])
	currentModel := defaultModel
	reader := bufio.NewReader(f)
	currentOffset := fromOffset
	var usages []model.TokenUsage

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			lineLen := int64(len(line))
			var entry transcriptEntry
			if err := json.Unmarshal(line, &entry); err == nil {
				if entry.Type == "USER_INPUT" && entry.Content != "" {
					if m := modelChangeRe.FindStringSubmatch(entry.Content); len(m) > 1 {
						if norm := normalizeDisplayName(m[1]); norm != "" {
							currentModel = norm
						}
					}
				} else if entry.Type == "PLANNER_RESPONSE" && (entry.InputTokens > 0 || entry.OutputTokens > 0) {
					input := entry.InputTokens
					cached := entry.CacheReadTokens
					totalInput := input + cached
					output := entry.OutputTokens
					ts := parseTimestamp(entry.CreatedAt)
					uuid := fmt.Sprintf("agy:%s:%d", cascadeID, entry.StepIndex)

					usages = append(usages, model.TokenUsage{
						Source:       antigravity.Source,
						Model:        currentModel,
						Project:      project,
						InputTokens:  totalInput,
						CachedTokens: cached,
						OutputTokens: output,
						Timestamp:    ts,
						UUID:         uuid,
					})
				}
			}
			currentOffset += lineLen
		}
		if readErr != nil {
			break
		}
	}
	return usages, currentOffset, nil
}
