package dashboard

import (
	"testing"
	"time"
)

func TestStripEffortOrThinkingSuffix(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"gemini-4-neon", "gemini-4-neon"},
		{"gemini-4-carbon", "gemini-4-carbon"},
		{"claude-opus-5-5-high", "claude-opus-5-5"},
		{"claude-sonnet-5-5-medium", "claude-sonnet-5-5"},
		{"claude-opus-4-6-thinking", "claude-opus-4-6"},
		{"gemini-3.5-flash-extra-low", "gemini-3.5-flash"},
		{"gemini-4-neon-xhigh", "gemini-4-neon"},
		{"gemini-4-neon-low", "gemini-4-neon"},
		{"Claude-Opus-5-5-HIGH-Thinking", "claude-opus-5-5"},
		{"gemini-3.5-flash-extra-low-thinking", "gemini-3.5-flash"},
		{"gemini-3.8-flash-n", "gemini-3.8-flash-n"},
		{"gemini-4-neon-a", "gemini-4-neon-a"},
		{"gemini-4-neon-ss", "gemini-4-neon-ss"},
		{"gemini-4-neon-a-high", "gemini-4-neon-a"},
		{"gemini-flash-worker-agy", "gemini-flash-worker-agy"},
		{"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-neon"},
	}
	for _, tc := range cases {
		if got := stripEffortOrThinkingSuffix(tc.in); got != tc.want {
			t.Errorf("stripEffortOrThinkingSuffix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHeatmapWindow(t *testing.T) {
	midDay := time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC)
	today := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	tomorrow := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

	// 1h mid-day: 1 calendar day.
	qStart, qEnd, fStart, days := heatmapWindow(midDay, "1h")
	if !qStart.Equal(midDay.Add(-time.Hour)) || !qEnd.After(midDay) || qEnd.After(tomorrow) || !fStart.Equal(today) || days != 1 {
		t.Fatalf("1h mid-day mismatch: qStart=%v qEnd=%v fStart=%v days=%d", qStart, qEnd, fStart, days)
	}

	// 1h crossing midnight UTC: 2 calendar days.
	afterMidnight := time.Date(2026, 12, 7, 0, 30, 0, 0, time.UTC)
	qStart, qEnd, fStart, days = heatmapWindow(afterMidnight, "1h")
	if !qStart.Equal(afterMidnight.Add(-time.Hour)) || !fStart.Equal(today.AddDate(0, 0, -1)) || days != 2 {
		t.Fatalf("1h crossing midnight mismatch: qStart=%v qEnd=%v fStart=%v days=%d", qStart, qEnd, fStart, days)
	}

	// 1h within 1ms of midnight: queryEnd clamped to tomorrow so next-day events cannot leak in.
	nearMidnight := time.Date(2026, 12, 7, 23, 59, 59, 999500000, time.UTC)
	_, qEnd, _, days = heatmapWindow(nearMidnight, "1h")
	if !qEnd.Equal(tomorrow) || days != 1 {
		t.Fatalf("1h near midnight clamp mismatch: qEnd=%v days=%d", qEnd, days)
	}

	// 24h mid-day: 2 calendar days (yesterday + today).
	qStart, qEnd, fStart, days = heatmapWindow(midDay, "24h")
	if !qStart.Equal(midDay.Add(-24*time.Hour)) || !qEnd.After(midDay) || qEnd.After(tomorrow) || !fStart.Equal(today.AddDate(0, 0, -1)) || days != 2 {
		t.Fatalf("24h mid-day mismatch: qStart=%v qEnd=%v fStart=%v days=%d", qStart, qEnd, fStart, days)
	}

	// Fixed-day periods.
	fixedCases := []struct {
		period string
		days   int
	}{
		{"7d", 7},
		{"30d", 30},
		{"3mo", 90},
		{"6mo", 180},
		{"1y", 365},
	}
	for _, tc := range fixedCases {
		qStart, qEnd, fStart, days = heatmapWindow(midDay, tc.period)
		wantStart := today.AddDate(0, 0, -(tc.days - 1))
		if !qStart.Equal(wantStart) || !qEnd.Equal(tomorrow) || !fStart.Equal(wantStart) || days != tc.days {
			t.Fatalf("%s mismatch: qStart=%v qEnd=%v fStart=%v days=%d (want start=%v days=%d)",
				tc.period, qStart, qEnd, fStart, days, wantStart, tc.days)
		}
	}

	// ALL: zero queryStart, tomorrow queryEnd, days == 0.
	qStart, qEnd, fStart, days = heatmapWindow(midDay, "ALL")
	if !qStart.IsZero() || !qEnd.Equal(tomorrow) || !fStart.IsZero() || days != 0 {
		t.Fatalf("ALL mismatch: qStart=%v qEnd=%v fStart=%v days=%d", qStart, qEnd, fStart, days)
	}
}
