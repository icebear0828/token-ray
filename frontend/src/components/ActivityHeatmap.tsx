import React, { useLayoutEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { CurrencyCode, HeatmapPoint, TimeWindowLabel } from "../types/telemetry";
import { formatCompactNumber, formatCost } from "../utils/formatters";

const DAY_MS = 86_400_000;
const MAX_CALENDAR_SPAN_DAYS = 4000;
const CELL_SIZE = 14;
const CELL_GAP = 3;
const COL_PITCH = CELL_SIZE + CELL_GAP;
const MIN_MONTH_LABEL_GAP_COLS = 3;
const MIN_YEAR_LABEL_GAP_COLS = 4;

const WEEKDAY_KEYS = [
  "charts.weekday_sun",
  "charts.weekday_mon",
  "charts.weekday_tue",
  "charts.weekday_wed",
  "charts.weekday_thu",
  "charts.weekday_fri",
  "charts.weekday_sat",
] as const;

interface MonthHeaderLabel {
  colIdx: number;
  monthIndex: number;
  year: number;
  showYear: boolean;
}

interface ShortWindowDay {
  point: HeatmapPoint;
  weekdayIdx: number;
  shortDate: string;
  monthIndex: number | null;
  year: number | null;
  showMonth: boolean;
  showYear: boolean;
}

interface ActivityHeatmapProps {
  data: HeatmapPoint[];
  currency: CurrencyCode;
  windowLabel?: TimeWindowLabel | string;
  refreshing?: boolean;
}

function parseUTCDateMs(isoDate: string): number | null {
  const dt = new Date(`${isoDate}T00:00:00Z`);
  const ms = dt.getTime();
  return Number.isNaN(ms) ? null : ms;
}

export const ActivityHeatmap = React.memo(function ActivityHeatmap({
  data,
  currency,
  windowLabel,
  refreshing = false,
}: ActivityHeatmapProps) {
  const { t } = useTranslation();
  const [hoveredCell, setHoveredCell] = useState<HeatmapPoint | null>(null);
  const scrollContainerRef = useRef<HTMLDivElement | null>(null);

  const formattedWindowLabel = (windowLabel || "30d").toUpperCase();

  const rangeKey = useMemo(() => {
    const safe = data ?? [];
    const first = safe[0]?.date ?? "";
    const last = safe[safe.length - 1]?.date ?? "";
    return `${formattedWindowLabel}|${safe.length}|${first}|${last}`;
  }, [data, formattedWindowLabel]);

  const {
    weeks,
    monthLabels,
    shortDays,
    isShortWindow,
    maxTokens,
    activeDays,
    totalEvents,
    dateRangeLabel,
  } = useMemo(() => {
    const safe = data ?? [];
    let maxTok = 0;
    let active = 0;
    let eventsSum = 0;
    let minYear: number | null = null;
    let maxYear: number | null = null;

    const parsedMs: (number | null)[] = new Array(safe.length);

    for (let i = 0; i < safe.length; i += 1) {
      const pt = safe[i];
      if (pt.tokens > maxTok) maxTok = pt.tokens;
      if (pt.tokens > 0 || pt.events > 0) active += 1;
      eventsSum += pt.events || 0;

      const ms = parseUTCDateMs(pt.date);
      parsedMs[i] = ms;
      if (ms !== null) {
        const yr = new Date(ms).getUTCFullYear();
        if (minYear === null || yr < minYear) minYear = yr;
        if (maxYear === null || yr > maxYear) maxYear = yr;
      }
    }

    const spansMultipleYears =
      minYear !== null && maxYear !== null && maxYear > minYear;

    const firstDateStr = safe[0]?.date ?? "";
    const lastDateStr = safe[safe.length - 1]?.date ?? "";
    const rangeLabel =
      firstDateStr && lastDateStr
        ? firstDateStr === lastDateStr
          ? firstDateStr
          : `${firstDateStr} – ${lastDateStr}`
        : "";

    const shortWindow = safe.length > 0 && safe.length <= 7;

    if (shortWindow) {
      const days: ShortWindowDay[] = [];
      let lastMonthKey: number | null = null;
      let lastLabeledYear: number | null = null;

      for (let i = 0; i < safe.length; i += 1) {
        const pt = safe[i];
        const ms = parsedMs[i];
        const dt = ms !== null ? new Date(ms) : null;
        const weekdayIdx = dt ? dt.getUTCDay() : 0;
        const monthIndex = dt ? dt.getUTCMonth() : null;
        const year = dt ? dt.getUTCFullYear() : null;
        const monthKey = year !== null && monthIndex !== null ? year * 12 + monthIndex : null;
        const showMonth = monthKey !== null && (i === 0 || monthKey !== lastMonthKey);
        const showYear =
          showMonth &&
          spansMultipleYears &&
          year !== null &&
          (monthIndex === 0 || lastLabeledYear === null || year !== lastLabeledYear);

        if (showMonth) {
          lastMonthKey = monthKey;
          if (year !== null) lastLabeledYear = year;
        }

        days.push({
          point: pt,
          weekdayIdx,
          shortDate: pt.date.length >= 10 ? pt.date.slice(5, 10) : pt.date,
          monthIndex,
          year,
          showMonth,
          showYear,
        });
      }

      return {
        weeks: [] as (HeatmapPoint | null)[][],
        monthLabels: [] as MonthHeaderLabel[],
        shortDays: days,
        isShortWindow: true,
        maxTokens: maxTok,
        activeDays: active,
        totalEvents: eventsSum,
        dateRangeLabel: rangeLabel,
      };
    }

    // Group into columns of 7 days (Sunday=0 .. Saturday=6) aligned by UTC calendar date
    const cols: (HeatmapPoint | null)[][] = [];
    if (safe.length > 0) {
      const firstMs = parsedMs[0];
      const lastMs = parsedMs[safe.length - 1];
      const canAlignByDate =
        firstMs !== null &&
        lastMs !== null &&
        lastMs >= firstMs &&
        (lastMs - firstMs) / DAY_MS < MAX_CALENDAR_SPAN_DAYS &&
        parsedMs.every((ms) => ms !== null && ms >= firstMs);

      if (canAlignByDate && firstMs !== null) {
        const startDay = new Date(firstMs).getUTCDay();
        const startSundayMs = firstMs - startDay * DAY_MS;

        for (let i = 0; i < safe.length; i += 1) {
          const ms = parsedMs[i];
          if (ms === null) continue;
          const dayOffset = Math.round((ms - startSundayMs) / DAY_MS);
          const colIdx = Math.floor(dayOffset / 7);
          const rowIdx = ((dayOffset % 7) + 7) % 7;
          while (cols.length <= colIdx) {
            cols.push(Array<HeatmapPoint | null>(7).fill(null));
          }
          cols[colIdx][rowIdx] = safe[i];
        }
      } else {
        const startDay = firstMs !== null ? new Date(firstMs).getUTCDay() : 0;
        let currentWeek: (HeatmapPoint | null)[] = Array<HeatmapPoint | null>(startDay).fill(null);

        for (const item of safe) {
          currentWeek.push(item);
          if (currentWeek.length === 7) {
            cols.push(currentWeek);
            currentWeek = [];
          }
        }
        if (currentWeek.length > 0) {
          while (currentWeek.length < 7) {
            currentWeek.push(null);
          }
          cols.push(currentWeek);
        }
      }
    }

    // Representative (year, month) for each week column from its first valid cell
    const colMeta: ({ year: number; month: number; monthKey: number } | null)[] = cols.map(
      (week) => {
        const firstValid = week.find((c): c is HeatmapPoint => c !== null);
        if (!firstValid) return null;
        const ms = parseUTCDateMs(firstValid.date);
        if (ms === null) return null;
        const dt = new Date(ms);
        const year = dt.getUTCFullYear();
        const month = dt.getUTCMonth();
        return { year, month, monthKey: year * 12 + month };
      }
    );

    // Emit non-overlapping month labels (min spacing >= 3 cols, >= 4 cols after a year-qualified label)
    const labels: MonthHeaderLabel[] = [];
    let prevLabelColIdx = -1;
    let prevLabelShowYear = false;
    let lastEmittedMonthKey = -1;
    let lastLabeledYear: number | null = null;

    for (let colIdx = 0; colIdx < cols.length; colIdx += 1) {
      const meta = colMeta[colIdx];
      if (!meta || meta.monthKey === lastEmittedMonthKey) continue;

      if (prevLabelColIdx === -1) {
        // Avoid labeling a 1-column stub month at col 0 when col 1 already starts a new month
        if (colIdx === 0 && cols.length > 2) {
          const nextMeta = colMeta[1];
          if (nextMeta && nextMeta.monthKey !== meta.monthKey) {
            continue;
          }
        }
        labels.push({
          colIdx,
          monthIndex: meta.month,
          year: meta.year,
          showYear: spansMultipleYears,
        });
        prevLabelColIdx = colIdx;
        prevLabelShowYear = spansMultipleYears;
        lastEmittedMonthKey = meta.monthKey;
        lastLabeledYear = meta.year;
      } else {
        const minGap = prevLabelShowYear ? MIN_YEAR_LABEL_GAP_COLS : MIN_MONTH_LABEL_GAP_COLS;
        if (colIdx - prevLabelColIdx >= minGap) {
          const showYear =
            spansMultipleYears &&
            (meta.month === 0 || lastLabeledYear === null || meta.year !== lastLabeledYear);
          labels.push({
            colIdx,
            monthIndex: meta.month,
            year: meta.year,
            showYear,
          });
          prevLabelColIdx = colIdx;
          prevLabelShowYear = showYear;
          lastEmittedMonthKey = meta.monthKey;
          lastLabeledYear = meta.year;
        }
      }
    }

    return {
      weeks: cols,
      monthLabels: labels,
      shortDays: [] as ShortWindowDay[],
      isShortWindow: false,
      maxTokens: maxTok,
      activeDays: active,
      totalEvents: eventsSum,
      dateRangeLabel: rangeLabel,
    };
  }, [data]);

  // Auto-scroll wide matrices to the rightmost (most recent) dates when window/range changes
  useLayoutEffect(() => {
    setHoveredCell(null);
    const el = scrollContainerRef.current;
    if (!el) return;
    if (el.scrollWidth > el.clientWidth) {
      el.scrollLeft = el.scrollWidth;
    } else {
      el.scrollLeft = 0;
    }
  }, [rangeKey]);

  const formatMonthLabel = (monthIndex: number, year: number, showYear: boolean): string => {
    const monthText = t(`charts.month_${monthIndex}`);
    if (!showYear) return monthText;
    return t("charts.heatmap_month_year", {
      month: monthText,
      year: String(year).slice(-2),
    });
  };

  const getCellLevelClass = (tokens: number): string => {
    if (!tokens || tokens <= 0 || maxTokens <= 0) {
      return "bg-slate-100 hover:ring-1 hover:ring-slate-400 dark:bg-slate-800/80 dark:hover:ring-slate-500";
    }
    const ratio = tokens / maxTokens;
    if (ratio < 0.22) {
      return "bg-emerald-200 hover:ring-1 hover:ring-emerald-600 dark:bg-emerald-950 dark:ring-1 dark:ring-inset dark:ring-emerald-800/70 dark:hover:ring-emerald-500";
    }
    if (ratio < 0.48) {
      return "bg-emerald-300 hover:ring-1 hover:ring-emerald-700 dark:bg-emerald-800 dark:hover:ring-emerald-400";
    }
    if (ratio < 0.75) {
      return "bg-emerald-500 hover:ring-1 hover:ring-emerald-800 dark:bg-emerald-600 dark:hover:ring-emerald-300";
    }
    return "bg-emerald-700 hover:ring-1 hover:ring-slate-900 dark:bg-emerald-400 dark:hover:ring-emerald-200";
  };

  const matrixWidthPx = Math.max(weeks.length * COL_PITCH - CELL_GAP, 48);

  return (
    <section
      data-testid="activity-heatmap"
      data-window={formattedWindowLabel}
      className="rounded-xl border border-slate-200/90 bg-white p-5 shadow-[0_1px_2px_rgba(15,23,42,0.03)] dark:border-slate-800 dark:bg-slate-900 dark:shadow-none"
    >
      {/* Top Row: Title, Active Window Badge & Summary Pills */}
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="text-[11px] font-semibold tracking-wider text-slate-400 uppercase dark:text-slate-500">
            {t("charts.heatmap_sub")}
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-2">
            <h3 className="text-sm font-semibold text-slate-900 dark:text-slate-100">
              {t("charts.heatmap_title")}
            </h3>
            <span
              data-testid="heatmap-window-badge"
              className="font-mono-num inline-flex items-center rounded-md border border-slate-200/90 bg-slate-100 px-2 py-0.5 text-[10px] font-semibold tracking-wider text-slate-600 uppercase dark:border-slate-700/80 dark:bg-slate-800 dark:text-slate-300"
            >
              {formattedWindowLabel}
            </span>
            {dateRangeLabel && (
              <span
                data-testid="heatmap-date-range"
                className="font-mono-num text-[11px] text-slate-400 dark:text-slate-500"
              >
                {dateRangeLabel}
              </span>
            )}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-3 text-xs sm:gap-4">
          <div className="flex items-center gap-1.5">
            <span className="text-slate-400 dark:text-slate-500">{t("charts.active_days")}:</span>
            <span className="font-mono-num font-semibold text-slate-800 dark:text-slate-200">
              {t("charts.days_unit", { count: activeDays })}
            </span>
          </div>
          <div className="h-3 w-px bg-slate-200 dark:bg-slate-800" />
          <div className="flex items-center gap-1.5">
            <span className="text-slate-400 dark:text-slate-500">{t("charts.peak_tokens")}:</span>
            <span className="font-mono-num font-semibold text-slate-800 dark:text-slate-200">
              {formatCompactNumber(maxTokens)}
            </span>
          </div>
          <div className="h-3 w-px bg-slate-200 dark:bg-slate-800" />
          <div className="flex items-center gap-1.5">
            <span className="text-slate-400 dark:text-slate-500">{t("charts.total_events")}:</span>
            <span className="font-mono-num font-semibold text-slate-800 dark:text-slate-200">
              {formatCompactNumber(totalEvents)}
            </span>
          </div>
        </div>
      </div>

      {/* Interactive Matrix Scroll Wrapper */}
      <div
        ref={scrollContainerRef}
        data-testid="heatmap-scroll-container"
        className={`overflow-x-auto pb-1 transition-opacity duration-150 ${
          refreshing ? "opacity-60" : "opacity-100"
        }`}
      >
        {isShortWindow ? (
          /* Short-window compact daily strip (1h / 24h / 7d) */
          <div
            className="flex items-end gap-2.5 py-0.5"
            onMouseLeave={() => setHoveredCell(null)}
          >
            {shortDays.map((day) => (
              <div
                key={day.point.date}
                className={
                  shortDays.length <= 2
                    ? "w-28 shrink-0"
                    : "min-w-[82px] max-w-[136px] flex-1"
                }
              >
                <div className="mb-1.5 h-4 text-[10px] font-medium text-slate-400 dark:text-slate-500">
                  {day.showMonth && day.monthIndex !== null && day.year !== null && (
                    <span
                      data-testid="heatmap-month-label"
                      className="block leading-4 whitespace-nowrap"
                    >
                      {formatMonthLabel(day.monthIndex, day.year, day.showYear)}
                    </span>
                  )}
                </div>
                <div
                  data-testid="heatmap-cell"
                  data-date={day.point.date}
                  data-tokens={day.point.tokens}
                  data-cost={day.point.cost}
                  onMouseEnter={() => setHoveredCell(day.point)}
                  onMouseLeave={() => setHoveredCell(null)}
                  className={`h-8 w-full cursor-pointer rounded-md transition-transform duration-100 hover:scale-[1.03] ${getCellLevelClass(
                    day.point.tokens
                  )}`}
                />
                <div className="mt-1.5 flex items-center justify-between gap-1 text-[10px]">
                  <span className="font-mono-num text-slate-500 dark:text-slate-400">
                    {day.shortDate}
                  </span>
                  <span className="text-slate-400 dark:text-slate-500">
                    {t(WEEKDAY_KEYS[day.weekdayIdx])}
                  </span>
                </div>
              </div>
            ))}
          </div>
        ) : weeks.length === 0 ? (
          <div className="py-6 text-center text-xs text-slate-400 dark:text-slate-500">
            {t("charts.heatmap_empty")}
          </div>
        ) : (
          /* Multi-week GitHub-style calendar matrix (30d / 3mo / 6mo / 1y / ALL) */
          <div className="inline-block min-w-full pr-6">
            {/* Month Header Row */}
            <div
              className="relative mb-1.5 ml-9 h-4 text-[10px] font-medium text-slate-400 dark:text-slate-500"
              style={{ width: `${matrixWidthPx}px` }}
            >
              {monthLabels.map((lbl) => (
                <span
                  key={`${lbl.year}-${lbl.monthIndex}-${lbl.colIdx}`}
                  data-testid="heatmap-month-label"
                  style={{ left: `${lbl.colIdx * COL_PITCH}px` }}
                  className="absolute top-0 leading-4 whitespace-nowrap"
                >
                  {formatMonthLabel(lbl.monthIndex, lbl.year, lbl.showYear)}
                </span>
              ))}
            </div>

            {/* Grid Body: Weekday labels + Week columns */}
            <div className="flex items-start gap-2">
              {/* Weekday Anchors */}
              <div className="flex w-7 shrink-0 flex-col gap-[3px] text-[10px] leading-[14px] text-slate-400 dark:text-slate-500">
                <span className="h-[14px]" />
                <span className="h-[14px]">{t("charts.weekday_mon")}</span>
                <span className="h-[14px]" />
                <span className="h-[14px]">{t("charts.weekday_wed")}</span>
                <span className="h-[14px]" />
                <span className="h-[14px]">{t("charts.weekday_fri")}</span>
                <span className="h-[14px]" />
              </div>

              {/* Week Columns */}
              <div
                className="flex gap-[3px]"
                onMouseLeave={() => setHoveredCell(null)}
              >
                {weeks.map((week, colIdx) => (
                  <div key={colIdx} className="flex flex-col gap-[3px]">
                    {week.map((cell, rowIdx) => {
                      if (!cell) {
                        return (
                          <div
                            key={`empty-${colIdx}-${rowIdx}`}
                            className="h-[14px] w-[14px] rounded-[3px] bg-transparent"
                          />
                        );
                      }
                      return (
                        <div
                          key={cell.date}
                          data-testid="heatmap-cell"
                          data-date={cell.date}
                          data-tokens={cell.tokens}
                          data-cost={cell.cost}
                          onMouseEnter={() => setHoveredCell(cell)}
                          onMouseLeave={() => setHoveredCell(null)}
                          className={`h-[14px] w-[14px] cursor-pointer rounded-[3px] transition-transform duration-100 hover:scale-125 ${getCellLevelClass(
                            cell.tokens
                          )}`}
                        />
                      );
                    })}
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}
      </div>

      {/* Bottom Readout & Legend Bar */}
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-slate-100 pt-2.5 text-xs dark:border-slate-800">
        <div className="flex min-h-[20px] flex-wrap items-center gap-2.5">
          {hoveredCell ? (
            <>
              <span className="font-mono-num font-semibold text-slate-800 dark:text-slate-100">
                {hoveredCell.date}
              </span>
              <span className="text-slate-300 dark:text-slate-700">·</span>
              <span className="font-mono-num text-slate-600 dark:text-slate-400">
                <strong className="text-slate-900 dark:text-slate-100">
                  {formatCompactNumber(hoveredCell.tokens)}
                </strong>{" "}
                {t("charts.unit_tokens")}
              </span>
              <span className="text-slate-300 dark:text-slate-700">·</span>
              <span className="font-mono-num text-slate-600 dark:text-slate-400">
                <strong className="text-slate-900 dark:text-slate-100">
                  {formatCost(hoveredCell.cost, currency)}
                </strong>
              </span>
              <span className="text-slate-300 dark:text-slate-700">·</span>
              <span className="font-mono-num text-slate-500 dark:text-slate-400">
                {t("charts.unit_events", { count: hoveredCell.events })}
              </span>
            </>
          ) : (
            <span className="text-[11px] text-slate-400 dark:text-slate-500">
              {t("charts.hover_hint")}
            </span>
          )}
        </div>

        {/* Intensity Scale Legend */}
        <div className="flex items-center gap-1.5 text-[10px] text-slate-400 dark:text-slate-500">
          <span>{t("charts.less")}</span>
          <span className="h-2.5 w-2.5 rounded-[2px] bg-slate-100 dark:bg-slate-800/80" />
          <span className="h-2.5 w-2.5 rounded-[2px] bg-emerald-200 dark:bg-emerald-950 dark:ring-1 dark:ring-inset dark:ring-emerald-800/70" />
          <span className="h-2.5 w-2.5 rounded-[2px] bg-emerald-300 dark:bg-emerald-800" />
          <span className="h-2.5 w-2.5 rounded-[2px] bg-emerald-500 dark:bg-emerald-600" />
          <span className="h-2.5 w-2.5 rounded-[2px] bg-emerald-700 dark:bg-emerald-400" />
          <span>{t("charts.more")}</span>
        </div>
      </div>
    </section>
  );
});
