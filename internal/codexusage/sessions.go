package codexusage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ai-flight-dashboard/internal/model"
	"ai-flight-dashboard/internal/source"
	"ai-flight-dashboard/internal/watcher"
)

type codexSessionLine struct {
	Timestamp string              `json:"timestamp"`
	Type      string              `json:"type"`
	Payload   codexSessionPayload `json:"payload"`
}

type codexSessionPayload struct {
	ID    string            `json:"id"`
	CWD   string            `json:"cwd"`
	Model string            `json:"model"`
	Type  string            `json:"type"`
	Role  string            `json:"role"`
	Info  *codexSessionInfo `json:"info"`
}

type codexSessionInfo struct {
	TotalTokenUsage codexSessionTokenUsage `json:"total_token_usage"`
	LastTokenUsage  codexSessionTokenUsage `json:"last_token_usage"`
}

type codexSessionTokenUsage struct {
	InputTokens           int `json:"input_tokens"`
	CachedInputTokens     int `json:"cached_input_tokens"`
	OutputTokens          int `json:"output_tokens"`
	ReasoningOutputTokens int `json:"reasoning_output_tokens"`
}

type codexSessionTotal struct {
	id          string
	cwd         string
	model       string
	ts          time.Time
	tokens      codexSessionTokenUsage
	hasTokens   bool
	durationMS  int64
	timedOutput int
}

func (s *Scanner) scanSessions(threads map[string]threadInfo, full bool, offsets map[string]int64) (int, bool, error) {
	if s.SessionsDir == "" {
		return 0, false, nil
	}
	if _, err := os.Stat(s.SessionsDir); err != nil {
		return 0, false, nil
	}
	if full {
		return s.walkSessions(threads, offsets)
	}
	return s.scanKnownSessions(threads, offsets)
}

func (s *Scanner) walkSessions(threads map[string]threadInfo, offsets map[string]int64) (int, bool, error) {
	count := 0
	hasSessionTotals := false
	now := time.Now()
	hotWindow := s.effectiveHotWindow()
	nextHot := make(map[string]struct{})
	err := filepath.WalkDir(s.SessionsDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		n, hasTotals, hot, err := s.scanSessionFile(path, threads, offsets, now, hotWindow)
		if err != nil {
			return err
		}
		count += n
		if hasTotals {
			hasSessionTotals = true
		}
		if hot {
			nextHot[path] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return count, hasSessionTotals, err
	}
	s.hotSessions = nextHot
	s.hasSessionTotals = hasSessionTotals
	return count, hasSessionTotals, nil
}

// scanKnownSessions revisits active (hot) session files without walking the
// sessions tree or stat'ing hundreds of cold historical sessions on every tick.
func (s *Scanner) scanKnownSessions(threads map[string]threadInfo, offsets map[string]int64) (int, bool, error) {
	count := 0
	hasSessionTotals := s.hasSessionTotals
	now := time.Now()
	hotWindow := s.effectiveHotWindow()

	if s.hotSessions != nil {
		for path := range s.hotSessions {
			n, hasTotals, hot, err := s.scanSessionFile(path, threads, offsets, now, hotWindow)
			if err != nil {
				return count, hasSessionTotals, err
			}
			count += n
			if hasTotals {
				hasSessionTotals = true
			}
			if !hot {
				delete(s.hotSessions, path)
			}
		}
		s.hasSessionTotals = hasSessionTotals
		return count, hasSessionTotals, nil
	}

	for key := range offsets {
		if !strings.HasPrefix(key, sessionOffsetPrefix) {
			continue
		}
		path := filepath.FromSlash(strings.TrimPrefix(key, sessionOffsetPrefix))
		n, hasTotals, _, err := s.scanSessionFile(path, threads, offsets, now, hotWindow)
		if err != nil {
			return count, hasSessionTotals, err
		}
		count += n
		if hasTotals {
			hasSessionTotals = true
		}
	}
	s.hasSessionTotals = hasSessionTotals
	return count, hasSessionTotals, nil
}

func (s *Scanner) scanSessionFile(path string, threads map[string]threadInfo, offsets map[string]int64, now time.Time, hotWindow time.Duration) (int, bool, bool, error) {
	if s.sessionStatHook != nil {
		s.sessionStatHook(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, false, false, nil
	}
	hot := now.Sub(info.ModTime()) <= hotWindow
	offsetKey := sessionOffsetPrefix + filepath.ToSlash(path)
	offset, err := s.offsetFor(offsets, offsetKey)
	if err != nil {
		return 0, false, hot, err
	}
	if info.Size() == offset && offset > 0 {
		return 0, true, hot, nil
	}

	total, err := parseCodexSessionFile(path, info.ModTime())
	if err != nil || !total.hasTokens {
		return 0, false, hot, err
	}
	if thread, ok := threads[total.id]; ok {
		if total.model == "" {
			total.model = thread.model
		}
		if total.cwd == "" {
			total.cwd = thread.cwd
		}
	}
	if total.model == "" {
		total.model = "codex"
	}
	if total.id == "" {
		total.id = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	project := watcher.ExtractProjectNameFromCWD(total.cwd)
	if project == "" {
		project = "Default"
	}
	usage := model.TokenUsage{
		Source:            SourceName,
		Model:             total.model,
		Project:           project,
		InputTokens:       total.tokens.InputTokens,
		CachedTokens:      total.tokens.CachedInputTokens,
		OutputTokens:      total.tokens.OutputTokens,
		Thoughts:          total.tokens.ReasoningOutputTokens,
		DurationMS:        total.durationMS,
		TimedOutputTokens: total.timedOutput,
		Timestamp:         total.ts,
		UUID:              "codex-session:" + total.id,
	}
	write := func(sink source.Sink) error {
		if err := sink.Emit(usage, path); err != nil {
			return err
		}
		return sink.SetOffset(offsetKey, info.Size())
	}
	if runner, ok := s.sink.(source.TxRunner); ok {
		if err := runner.RunInTx(write); err != nil {
			return 0, true, hot, err
		}
	} else if err := write(s.sink); err != nil {
		return 0, true, hot, err
	}
	if offsets != nil {
		offsets[offsetKey] = info.Size()
	}
	return 1, true, hot, nil
}

func parseCodexSessionFile(path string, fallbackTime time.Time) (codexSessionTotal, error) {
	file, err := os.Open(path)
	if err != nil {
		return codexSessionTotal{}, err
	}
	defer file.Close()

	total := codexSessionTotal{ts: fallbackTime.UTC()}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	var boundary time.Time
	var requestStart time.Time
	var modelEnd time.Time
	var toolAfterOutput time.Time
	var toolResetPending bool
	var previousTotal codexSessionTokenUsage
	var havePreviousTotal bool
	for scanner.Scan() {
		var line codexSessionLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, line.Timestamp)
		at = at.UTC()

		switch line.Type {
		case "session_meta":
			if line.Payload.ID != "" {
				total.id = line.Payload.ID
			}
			if line.Payload.CWD != "" {
				total.cwd = line.Payload.CWD
			}
			if line.Payload.Model != "" {
				total.model = line.Payload.Model
			}
		case "turn_context":
			if !at.IsZero() {
				boundary = at
				requestStart, modelEnd, toolAfterOutput = time.Time{}, time.Time{}, time.Time{}
				toolResetPending = false
			}
		case "response_item":
			payloadType := line.Payload.Type
			switch {
			case strings.HasSuffix(payloadType, "_output"):
				if !at.IsZero() {
					boundary = at
					if !modelEnd.IsZero() {
						toolAfterOutput = at
						toolResetPending = true
					}
				}
			case payloadType == "message" && line.Payload.Role == "user":
				if !at.IsZero() {
					boundary = at
					requestStart, modelEnd, toolAfterOutput = time.Time{}, time.Time{}, time.Time{}
					toolResetPending = false
				}
			case payloadType == "reasoning" || strings.HasSuffix(payloadType, "_call") ||
				(payloadType == "message" && line.Payload.Role == "assistant"):
				if !at.IsZero() {
					if toolResetPending {
						// A model item after a tool result belongs to the next
						// request, so its clock starts at that tool result.
						requestStart = boundary
						toolResetPending = false
						toolAfterOutput = time.Time{}
					} else if requestStart.IsZero() && !boundary.IsZero() {
						requestStart = boundary
					}
					modelEnd = at
				}
			}
		case "event_msg":
			switch line.Payload.Type {
			case "task_started", "turn_aborted", "user_message":
				if !at.IsZero() {
					boundary = at
					requestStart, modelEnd, toolAfterOutput = time.Time{}, time.Time{}, time.Time{}
					toolResetPending = false
				}
			case "token_count":
				if line.Payload.Info == nil {
					continue
				}
				tokens := line.Payload.Info.TotalTokenUsage
				if tokens.InputTokens == 0 && tokens.CachedInputTokens == 0 && tokens.OutputTokens == 0 {
					continue
				}
				duplicate := havePreviousTotal && tokens == previousTotal
				previousTotal = tokens
				havePreviousTotal = true

				if !duplicate {
					start := requestStart
					if start.IsZero() {
						start = boundary
					}
					end := at
					// token_count can be flushed after local tools finish. When
					// a tool result and the count share one flush, stop at the
					// last model item instead of charging tool execution time.
					if !toolAfterOutput.IsZero() && !at.IsZero() && !modelEnd.IsZero() &&
						at.Sub(toolAfterOutput) <= 100*time.Millisecond {
						end = modelEnd
					}
					last := line.Payload.Info.LastTokenUsage
					if !start.IsZero() && !end.IsZero() && last.OutputTokens > 0 {
						if duration := end.Sub(start).Milliseconds(); duration > 0 {
							total.durationMS += duration
							total.timedOutput += last.OutputTokens
						}
					}
				}

				total.tokens = tokens
				total.hasTokens = true
				if !at.IsZero() {
					total.ts = at
					if at.After(boundary) {
						boundary = at
					}
				}
				requestStart, modelEnd, toolAfterOutput = time.Time{}, time.Time{}, time.Time{}
				toolResetPending = false
			}
		}
	}
	return total, scanner.Err()
}
