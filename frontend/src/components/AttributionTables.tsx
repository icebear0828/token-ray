import React, { useDeferredValue, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ChevronDown,
  ChevronRight,
  ChevronsUpDown,
  ChevronUp,
  Clock,
  CornerDownRight,
  FolderGit2,
  Search,
} from "lucide-react";
import { CurrencyCode, ModelStats, ModelVariant, ProjectStat, SourceStats } from "../types/telemetry";
import {
  calcBaseInput,
  formatCompactNumber,
  formatCost,
  formatExactNumber,
  formatPercent,
  formatTokenRate,
  formatUnitPrice,
  tokenRatePerSecond,
} from "../utils/formatters";
import { SourceBadge } from "./SourceBadge";

const PAGE_SIZE = 25;
const PAGE_STEP = 50;
const MAX_VARIANT_PREVIEW_PILLS = 2;
const EFFORT_OR_THINKING_SUFFIX_RE = /(?:-(?:extra-low|xhigh|high|medium|low|thinking))+$/i;

interface VariantSummaryPreview {
  pills: string[];
  overflowCount: number;
}

function stripEffortOrThinkingSuffix(raw: string): string {
  return raw.trim().replace(EFFORT_OR_THINKING_SUFFIX_RE, "");
}

function formatCompactModelEnum(modelEnum: string | undefined): string {
  const trimmed = modelEnum?.trim();
  if (!trimmed) return "";
  return trimmed.replace(/^MODEL_PLACEHOLDER_/i, "");
}

function getValidVariants(
  baseModel: string,
  variants: ModelVariant[] | undefined
): ModelVariant[] {
  if (!variants || variants.length === 0) return [];
  const nonEmpty = variants.filter(
    (variant) => typeof variant.raw_model === "string" && variant.raw_model.trim().length > 0
  );
  if (nonEmpty.length === 0) return [];
  const baseLower = baseModel.trim().toLowerCase();
  const hasGenuineVariant = nonEmpty.some(
    (variant) => stripEffortOrThinkingSuffix(variant.raw_model).toLowerCase() !== baseLower
  );
  return hasGenuineVariant ? nonEmpty : [];
}

function extractVariantSuffixOrAlias(baseModel: string, rawModel: string): string | null {
  const raw = rawModel.trim();
  const base = baseModel.trim();
  if (!raw) return null;
  const stripped = stripEffortOrThinkingSuffix(raw);
  const strippedLower = stripped.toLowerCase();
  const baseLower = base.toLowerCase();
  if (!stripped || strippedLower === baseLower) return null;
  if (base && strippedLower.startsWith(baseLower)) {
    const suffix = stripped.slice(base.length);
    if (/^[-_./:]/.test(suffix)) {
      return suffix;
    }
  }
  return raw;
}

function buildVariantPreview(baseModel: string, variants: ModelVariant[]): VariantSummaryPreview {
  const rawLabels: string[] = [];
  const seenRaw = new Set<string>();

  for (const variant of variants) {
    const rawLabel = extractVariantSuffixOrAlias(baseModel, variant.raw_model);
    if (rawLabel) {
      const key = rawLabel.toLowerCase();
      if (!seenRaw.has(key)) {
        seenRaw.add(key);
        rawLabels.push(rawLabel);
      }
    }
  }

  return {
    pills: rawLabels.slice(0, MAX_VARIANT_PREVIEW_PILLS),
    overflowCount: Math.max(0, rawLabels.length - MAX_VARIANT_PREVIEW_PILLS),
  };
}

function formatVariantLastSeen(iso: string): string {
  if (!iso) return "—";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, "0");
  const sameYear = date.getFullYear() === new Date().getFullYear();
  const monthDay = `${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
  const time = `${pad(date.getHours())}:${pad(date.getMinutes())}`;
  return sameYear ? `${monthDay} ${time}` : `${date.getFullYear()}-${monthDay} ${time}`;
}

function calcVariantCacheHitRate(inputTokens: number, cachedTokens: number): number {
  if (inputTokens <= 0) return 0;
  return Math.min(100, Math.max(0, (cachedTokens / inputTokens) * 100));
}

function variantRowKey(sourceName: string, model: string): string {
  return `${sourceName}::${model}`;
}

type ToolbarSortKey = "cost" | "tokens" | "cache" | "speed";
type ModelSortKey =
  | "model"
  | "events"
  | "base_input"
  | "cached"
  | "cache_write"
  | "output"
  | "speed"
  | "cache"
  | "cost"
  | "tokens";
type ProjectSortKey =
  | "project"
  | "events"
  | "base_input"
  | "cached"
  | "output"
  | "cache"
  | "share"
  | "cost"
  | "tokens";
type SortDir = "asc" | "desc";

interface AttributionTablesProps {
  sources: SourceStats[];
  projects?: ProjectStat[];
  windowLabel: string;
  isHydratingDetails: boolean;
  currency: CurrencyCode;
}

interface FlattenedModelRow extends ModelStats {
  sourceName: string;
}

interface SortHeaderButtonProps {
  label: string;
  active: boolean;
  dir: SortDir;
  align?: "left" | "right";
  onClick: () => void;
}

function SortHeaderButton({
  label,
  active,
  dir,
  align = "right",
  onClick,
}: SortHeaderButtonProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={`inline-flex items-center gap-1 whitespace-nowrap font-semibold tracking-wider uppercase transition-colors hover:text-slate-700 dark:hover:text-slate-200 ${
        align === "right" ? "ml-auto justify-end" : "justify-start"
      } ${active ? "text-slate-800 dark:text-slate-100" : ""}`}
    >
      <span>{label}</span>
      {active ? (
        dir === "asc" ? (
          <ChevronUp className="h-3 w-3 shrink-0" aria-hidden="true" />
        ) : (
          <ChevronDown className="h-3 w-3 shrink-0" aria-hidden="true" />
        )
      ) : (
        <ChevronsUpDown className="h-3 w-3 shrink-0 opacity-45" aria-hidden="true" />
      )}
    </button>
  );
}

export const AttributionTables = React.memo(function AttributionTables({
  sources,
  projects,
  windowLabel,
  isHydratingDetails,
  currency,
}: AttributionTablesProps) {
  const { t } = useTranslation();
  const [query, setQuery] = useState("");
  const deferredQuery = useDeferredValue(query);

  const [toolbarSort, setToolbarSort] = useState<ToolbarSortKey>("cost");
  const [modelSortKey, setModelSortKey] = useState<ModelSortKey>("cost");
  const [modelSortDir, setModelSortDir] = useState<SortDir>("desc");
  const [projectSortKey, setProjectSortKey] = useState<ProjectSortKey>("cost");
  const [projectSortDir, setProjectSortDir] = useState<SortDir>("desc");
  const [visibleModelCount, setVisibleModelCount] = useState<number>(PAGE_SIZE);
  const [visibleProjectCount, setVisibleProjectCount] = useState<number>(PAGE_SIZE);
  const [expandedVariantRows, setExpandedVariantRows] = useState<Set<string>>(() => new Set());
  const modelsScrollRef = useRef<HTMLDivElement | null>(null);

  const toggleVariantRow = (rowKey: string) => {
    setExpandedVariantRows((prev) => {
      const next = new Set(prev);
      if (next.has(rowKey)) {
        next.delete(rowKey);
      } else {
        next.add(rowKey);
      }
      return next;
    });
  };
  const modelsSentinelRef = useRef<HTMLDivElement | null>(null);
  const projectsScrollRef = useRef<HTMLDivElement | null>(null);
  const projectsSentinelRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    setVisibleModelCount(PAGE_SIZE);
    setVisibleProjectCount(PAGE_SIZE);
  }, [deferredQuery, windowLabel]);

  const handleToolbarSort = (key: ToolbarSortKey) => {
    setToolbarSort(key);
    setModelSortKey(key);
    setModelSortDir("desc");
    if (key !== "speed") {
      setProjectSortKey(key);
      setProjectSortDir("desc");
    }
  };

  const toggleModelSort = (key: ModelSortKey) => {
    if (modelSortKey === key) {
      setModelSortDir((prev) => (prev === "desc" ? "asc" : "desc"));
    } else {
      setModelSortKey(key);
      setModelSortDir(key === "model" ? "asc" : "desc");
    }
    if (key === "cost" || key === "tokens" || key === "cache" || key === "speed") {
      setToolbarSort(key);
    }
  };

  const toggleProjectSort = (key: ProjectSortKey) => {
    if (projectSortKey === key) {
      setProjectSortDir((prev) => (prev === "desc" ? "asc" : "desc"));
    } else {
      setProjectSortKey(key);
      setProjectSortDir(key === "project" ? "asc" : "desc");
    }
  };

  const flattenedModels = useMemo(() => {
    const rows: FlattenedModelRow[] = [];
    for (const src of sources ?? []) {
      for (const m of src.models ?? []) {
        rows.push({
          ...m,
          sourceName: src.name,
        });
      }
    }
    const q = deferredQuery.trim().toLowerCase();
    const filtered = q
      ? rows.filter(
          (r) =>
            r.model.toLowerCase().includes(q) ||
            r.sourceName.toLowerCase().includes(q) ||
            getValidVariants(r.model, r.variants).some(
              (v) =>
                v.raw_model.toLowerCase().includes(q) ||
                (v.model_enum ?? "").toLowerCase().includes(q)
            )
        )
      : rows;

    const dirMultiplier = modelSortDir === "asc" ? 1 : -1;

    return [...filtered].sort((a, b) => {
      if (modelSortKey === "model") {
        const cmp = `${a.model}:${a.sourceName}`.localeCompare(`${b.model}:${b.sourceName}`);
        return cmp * dirMultiplier;
      }
      const metric = (row: FlattenedModelRow): number => {
        switch (modelSortKey) {
          case "events":
            return row.events;
          case "base_input":
            return calcBaseInput(row.input_tokens, row.cached_tokens, row.cache_creation_tokens);
          case "cached":
            return row.cached_tokens;
          case "cache_write":
            return row.cache_creation_tokens;
          case "output":
            return row.output_tokens;
          case "tokens":
            return row.input_tokens + row.output_tokens;
          case "cache":
            return row.cache_hit_rate;
          case "speed":
            return tokenRatePerSecond(row.timed_output_tokens, row.duration_ms) ?? -1;
          case "cost":
          default:
            return row.total_cost;
        }
      };
      if (modelSortKey === "speed") {
        const ra = tokenRatePerSecond(a.timed_output_tokens, a.duration_ms);
        const rb = tokenRatePerSecond(b.timed_output_tokens, b.duration_ms);
        if (ra === null && rb === null) return 0;
        if (ra === null) return 1;
        if (rb === null) return -1;
        return (ra - rb) * dirMultiplier;
      }
      return (metric(a) - metric(b)) * dirMultiplier;
    });
  }, [sources, deferredQuery, modelSortKey, modelSortDir]);

  const totalModelCost = useMemo(
    () =>
      (sources ?? []).reduce(
        (sum, src) =>
          sum + (src.models ?? []).reduce((mSum, m) => mSum + (m.total_cost || 0), 0),
        0
      ),
    [sources]
  );

  const filteredProjects = useMemo(() => {
    const list = projects ?? [];
    const q = deferredQuery.trim().toLowerCase();
    const filtered = q ? list.filter((p) => p.project.toLowerCase().includes(q)) : list;
    const dirMultiplier = projectSortDir === "asc" ? 1 : -1;

    return [...filtered].sort((a, b) => {
      if (projectSortKey === "project") {
        return a.project.localeCompare(b.project) * dirMultiplier;
      }
      const metric = (row: ProjectStat): number => {
        switch (projectSortKey) {
          case "events":
            return row.events;
          case "base_input":
            return calcBaseInput(row.input_tokens, row.cached_tokens, row.cache_creation_tokens);
          case "cached":
            return row.cached_tokens;
          case "output":
            return row.output_tokens;
          case "tokens":
            return row.input_tokens + row.output_tokens;
          case "cache":
            return row.cache_hit_rate;
          case "share":
          case "cost":
          default:
            return row.total_cost;
        }
      };
      return (metric(a) - metric(b)) * dirMultiplier;
    });
  }, [projects, deferredQuery, projectSortKey, projectSortDir]);

  const totalProjectCost = useMemo(
    () => (projects ?? []).reduce((acc, p) => acc + (p.total_cost || 0), 0),
    [projects]
  );

  const visibleModels = useMemo(
    () => flattenedModels.slice(0, visibleModelCount),
    [flattenedModels, visibleModelCount]
  );
  const visibleProjects = useMemo(
    () => filteredProjects.slice(0, visibleProjectCount),
    [filteredProjects, visibleProjectCount]
  );

  const remainingModels = Math.max(0, flattenedModels.length - visibleModels.length);
  const remainingProjects = Math.max(0, filteredProjects.length - visibleProjects.length);

  useEffect(() => {
    const sentinel = modelsSentinelRef.current;
    const root = modelsScrollRef.current;
    if (!sentinel || !root || remainingModels <= 0 || typeof IntersectionObserver === "undefined") {
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setVisibleModelCount((prev) => Math.min(flattenedModels.length, prev + PAGE_STEP));
        }
      },
      { root, threshold: 0.1 }
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [remainingModels, flattenedModels.length]);

  useEffect(() => {
    const sentinel = projectsSentinelRef.current;
    const root = projectsScrollRef.current;
    if (
      !sentinel ||
      !root ||
      remainingProjects <= 0 ||
      typeof IntersectionObserver === "undefined"
    ) {
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setVisibleProjectCount((prev) => Math.min(filteredProjects.length, prev + PAGE_STEP));
        }
      },
      { root, threshold: 0.1 }
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [remainingProjects, filteredProjects.length]);

  return (
    <div className="space-y-6">
      {/* Shared Search & Sort Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="relative w-full sm:w-72">
          <Search className="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-slate-400 dark:text-slate-500" />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("tables.search_placeholder")}
            className="w-full rounded-lg border border-slate-200 bg-white py-1.5 pr-3 pl-8 text-xs text-slate-800 placeholder:text-slate-400 focus:border-slate-900 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100 dark:placeholder:text-slate-500 dark:focus:border-sky-400"
          />
        </div>

        <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
          <span className="font-semibold tracking-wider text-slate-400 uppercase dark:text-slate-500">
            {t("tables.sort_label")}
          </span>
          {(["cost", "tokens", "cache", "speed"] as const).map((key) => (
            <button
              key={key}
              type="button"
              onClick={() => handleToolbarSort(key)}
              aria-pressed={toolbarSort === key}
              className={`rounded-md border px-2.5 py-1 font-medium transition-colors ${
                toolbarSort === key
                  ? "border-slate-900 bg-slate-900 text-white dark:border-slate-200 dark:bg-slate-100 dark:text-slate-950"
                  : "border-slate-200 bg-white text-slate-600 hover:bg-slate-50 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-300 dark:hover:bg-slate-800"
              }`}
            >
              {key === "cost"
                ? "COST"
                : key === "tokens"
                  ? "TOKENS"
                  : key === "cache"
                    ? "CACHE HIT"
                    : "SPEED"}
            </button>
          ))}
        </div>
      </div>

      {/* 1. Model Attribution Table */}
      <section className="overflow-hidden rounded-xl border border-slate-200/90 bg-white shadow-[0_1px_2px_rgba(15,23,42,0.03)] dark:border-slate-800 dark:bg-slate-900 dark:shadow-none">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-100 px-5 py-4 dark:border-slate-800">
          <div>
            <div className="text-[11px] font-semibold tracking-wider text-slate-400 uppercase dark:text-slate-500">
              {t("tables.models_sub")}
            </div>
            <h3 className="mt-0.5 text-sm font-semibold text-slate-900 dark:text-slate-100">
              {t("tables.models_title")}
            </h3>
          </div>
          <span className="font-mono-num rounded-md bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-300">
            {t("tables.models_count", { period: windowLabel, count: flattenedModels.length })}
          </span>
        </div>

        <div ref={modelsScrollRef} className="max-h-[580px] overflow-auto">
          <table className="w-full border-collapse text-left text-xs">
            <thead>
              <tr className="border-b border-slate-100 bg-slate-50/95 text-[10px] font-semibold tracking-wider text-slate-400 uppercase dark:border-slate-800 dark:bg-slate-900/95 dark:text-slate-500">
                <th
                  aria-sort={
                    modelSortKey === "model"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 py-2.5 pr-3 pl-5 backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_model")}
                    active={modelSortKey === "model"}
                    dir={modelSortDir}
                    align="left"
                    onClick={() => toggleModelSort("model")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "events"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_events")}
                    active={modelSortKey === "events"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("events")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "base_input"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_base_input")}
                    active={modelSortKey === "base_input"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("base_input")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "cached"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_cached")}
                    active={modelSortKey === "cached"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("cached")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "cache_write"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_cache_write")}
                    active={modelSortKey === "cache_write"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("cache_write")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "output"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_output")}
                    active={modelSortKey === "output"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("output")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "speed"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_speed")}
                    active={modelSortKey === "speed"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("speed")}
                  />
                </th>
                <th
                  aria-sort={
                    modelSortKey === "cache"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_hit_rate")}
                    active={modelSortKey === "cache"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("cache")}
                  />
                </th>
                <th className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95">
                  {t("tables.col_unit_price")}
                </th>
                <th
                  aria-sort={
                    modelSortKey === "cost"
                      ? modelSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 py-2.5 pr-5 pl-3 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_cost")}
                    active={modelSortKey === "cost"}
                    dir={modelSortDir}
                    onClick={() => toggleModelSort("cost")}
                  />
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
              {isHydratingDetails && flattenedModels.length === 0 ? (
                Array.from({ length: 4 }).map((_, idx) => (
                  <tr key={idx} className="animate-pulse">
                    <td className="py-3.5 pr-3 pl-5">
                      <div className="h-4 w-44 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-10 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-12 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-16 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-20 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="py-3.5 pr-5 pl-3">
                      <div className="ml-auto h-4 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                  </tr>
                ))
              ) : visibleModels.length === 0 ? (
                <tr>
                  <td
                    colSpan={10}
                    className="py-10 text-center text-xs text-slate-400 dark:text-slate-500"
                  >
                    {t("tables.empty_models")}
                  </td>
                </tr>
              ) : (
                visibleModels.map((row) => {
                  const baseInput = calcBaseInput(
                    row.input_tokens,
                    row.cached_tokens,
                    row.cache_creation_tokens
                  );
                  const costSharePct =
                    totalModelCost > 0 ? (row.total_cost / totalModelCost) * 100 : 0;
                  const rowKey = variantRowKey(row.sourceName, row.model);
                  const variants = getValidVariants(row.model, row.variants);
                  const hasVariants = variants.length > 0;
                  const isExpanded = hasVariants && expandedVariantRows.has(rowKey);
                  const preview = hasVariants ? buildVariantPreview(row.model, variants) : null;
                  const variantCountLabel =
                    variants.length === 1
                      ? t("tables.variant_count_one")
                      : t("tables.variant_count", { count: variants.length });
                  const variantToggleAriaLabel = isExpanded
                    ? t("tables.collapse_variants", { model: row.model, count: variants.length })
                    : t("tables.expand_variants", { model: row.model, count: variants.length });

                  return (
                    <React.Fragment key={rowKey}>
                      <tr
                        data-testid="model-attribution-row"
                        data-model={row.model}
                        data-source={row.sourceName}
                        onClick={
                          hasVariants
                            ? () => {
                                if (window.getSelection()?.toString()) return;
                                toggleVariantRow(rowKey);
                              }
                            : undefined
                        }
                        className={`transition-colors ${hasVariants ? "cursor-pointer" : ""} ${
                          isExpanded
                            ? "bg-violet-50/40 hover:bg-violet-50/70 dark:bg-violet-950/25 dark:hover:bg-violet-950/40"
                            : "hover:bg-slate-50/80 dark:hover:bg-slate-800/50"
                        }`}
                      >
                        <td className="py-3 pr-3 pl-5">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="font-mono-num font-semibold text-slate-900 dark:text-slate-100">
                              {row.model}
                            </span>
                            <SourceBadge source={row.sourceName} />
                            {hasVariants && preview && (
                              <button
                                type="button"
                                data-testid="model-variant-toggle"
                                aria-expanded={isExpanded}
                                aria-label={variantToggleAriaLabel}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  toggleVariantRow(rowKey);
                                }}
                                className={`inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 text-[10px] font-medium transition-colors ${
                                  isExpanded
                                    ? "border-violet-300 bg-violet-100/90 text-violet-800 dark:border-violet-600/80 dark:bg-violet-900/60 dark:text-violet-200"
                                    : "border-violet-200/90 bg-violet-50/80 text-violet-700 hover:border-violet-300 hover:bg-violet-100/80 dark:border-violet-800/80 dark:bg-violet-950/50 dark:text-violet-300 dark:hover:border-violet-700 dark:hover:bg-violet-900/50"
                                }`}
                              >
                                {preview.pills.map((pill) => (
                                  <span
                                    key={pill}
                                    title={pill}
                                    className="font-mono-num max-w-[180px] truncate rounded bg-white/90 px-1 py-px text-[10px] font-semibold text-violet-800 shadow-[inset_0_0_0_1px_rgba(124,58,237,0.12)] dark:bg-violet-950/90 dark:text-violet-200 dark:shadow-[inset_0_0_0_1px_rgba(167,139,250,0.2)]"
                                  >
                                    {pill}
                                  </span>
                                ))}
                                {preview.overflowCount > 0 && (
                                  <span className="font-mono-num text-[10px] font-semibold opacity-80">
                                    +{preview.overflowCount}
                                  </span>
                                )}
                                <span className="whitespace-nowrap">{variantCountLabel}</span>
                                <ChevronRight
                                  className={`h-3 w-3 shrink-0 transition-transform duration-150 ${
                                    isExpanded ? "rotate-90" : ""
                                  }`}
                                  aria-hidden="true"
                                />
                              </button>
                            )}
                          </div>
                        </td>
                        <td className="font-mono-num px-3 py-3 text-right text-slate-500 dark:text-slate-400">
                          {formatCompactNumber(row.events)}
                        </td>
                        <td
                          className="font-mono-num px-3 py-3 text-right font-medium text-slate-800 dark:text-slate-200"
                          title={formatExactNumber(baseInput)}
                        >
                          {formatCompactNumber(baseInput)}
                        </td>
                        <td
                          className="font-mono-num px-3 py-3 text-right font-medium text-emerald-700 dark:text-emerald-400"
                          title={formatExactNumber(row.cached_tokens)}
                        >
                          {formatCompactNumber(row.cached_tokens)}
                        </td>
                        <td
                          className="font-mono-num px-3 py-3 text-right text-slate-500 dark:text-slate-400"
                          title={formatExactNumber(row.cache_creation_tokens)}
                        >
                          {formatCompactNumber(row.cache_creation_tokens)}
                        </td>
                        <td
                          className="font-mono-num px-3 py-3 text-right text-slate-700 dark:text-slate-300"
                          title={formatExactNumber(row.output_tokens)}
                        >
                          {formatCompactNumber(row.output_tokens)}
                        </td>
                        <td
                          className="font-mono-num px-3 py-3 text-right text-slate-700 dark:text-slate-300"
                          title={
                            row.timed_events > 0
                              ? t("tables.speed_tooltip", { events: row.timed_events })
                              : undefined
                          }
                        >
                          {formatTokenRate(row.timed_output_tokens, row.duration_ms)}
                          {tokenRatePerSecond(row.timed_output_tokens, row.duration_ms) !== null
                            ? " tok/s"
                            : ""}
                        </td>
                        <td className="px-3 py-3 text-right">
                          <div className="inline-flex items-center justify-end gap-2">
                            <div className="h-1.5 w-12 overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
                              <div
                                style={{ width: `${Math.min(100, row.cache_hit_rate)}%` }}
                                className="h-full rounded-full bg-emerald-500 dark:bg-emerald-400"
                              />
                            </div>
                            <span className="font-mono-num w-11 text-right font-medium text-slate-700 dark:text-slate-300">
                              {formatPercent(row.cache_hit_rate)}
                            </span>
                          </div>
                        </td>
                        <td className="font-mono-num px-3 py-3 text-right text-[11px] text-slate-400 dark:text-slate-500">
                          {formatUnitPrice(row.input_price_per_m, currency)} /{" "}
                          {formatUnitPrice(row.cached_price_per_m, currency)} /{" "}
                          {formatUnitPrice(row.cache_creation_price_per_m, currency)} /{" "}
                          {formatUnitPrice(row.output_price_per_m, currency)}
                        </td>
                        <td className="py-3 pr-5 pl-3 text-right">
                          <div className="inline-flex flex-col items-end gap-1">
                            <span className="font-mono-num font-semibold text-slate-900 dark:text-slate-100">
                              {formatCost(row.total_cost, currency)}
                            </span>
                            <div
                              className="h-1 w-14 overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800"
                              aria-hidden="true"
                            >
                              <div
                                style={{
                                  width: `${Math.min(100, Math.max(costSharePct > 0 ? 3 : 0, costSharePct))}%`,
                                }}
                                className="h-full rounded-full bg-slate-700 dark:bg-sky-400"
                              />
                            </div>
                          </div>
                        </td>
                      </tr>
                      {isExpanded &&
                        variants.map((variant, vIdx) => {
                          const vBaseInput = calcBaseInput(
                            variant.input_tokens,
                            variant.cached_tokens,
                            variant.cache_creation_tokens
                          );
                          const vHitRate = calcVariantCacheHitRate(
                            variant.input_tokens,
                            variant.cached_tokens
                          );
                          const compactEnum = formatCompactModelEnum(variant.model_enum);
                          const vCostSharePct =
                            row.total_cost > 0 ? (variant.cost_usd / row.total_cost) * 100 : 0;

                          return (
                            <tr
                              key={`${rowKey}::${variant.raw_model}::${variant.model_enum ?? ""}::${vIdx}`}
                              data-testid="model-variant-row"
                              data-parent-model={row.model}
                              data-source={row.sourceName}
                              className="bg-slate-50/80 text-[11px] transition-colors hover:bg-slate-100/80 dark:bg-slate-950/50 dark:hover:bg-slate-800/45"
                            >
                              <td className="py-2 pr-3 pl-5">
                                <div className="ml-2 flex flex-wrap items-center gap-2 border-l-2 border-violet-300/80 pl-3 dark:border-violet-500/45">
                                  <CornerDownRight
                                    className="h-3 w-3 shrink-0 text-violet-400 dark:text-violet-400/80"
                                    aria-hidden="true"
                                  />
                                  {variant.raw_model ? (
                                    <span
                                      data-testid="model-variant-raw"
                                      title={variant.raw_model}
                                      aria-label={`${t("tables.variant_raw_model")}: ${variant.raw_model}`}
                                      className="font-mono-num font-medium text-slate-700 dark:text-slate-200"
                                    >
                                      {variant.raw_model}
                                    </span>
                                  ) : (
                                    <span
                                      data-testid="model-variant-raw"
                                      aria-label={`${t("tables.variant_raw_model")}: ${t("tables.variant_raw_empty")}`}
                                      className="font-mono-num italic text-slate-400 dark:text-slate-500"
                                    >
                                      {t("tables.variant_raw_empty")}
                                    </span>
                                  )}
                                  {compactEnum && (
                                    <span
                                      data-testid="model-variant-enum"
                                      title={variant.model_enum}
                                      aria-label={`${t("tables.variant_model_enum")}: ${variant.model_enum}`}
                                      className="font-mono-num inline-flex items-center rounded border border-slate-200/90 bg-slate-100/80 px-1.5 py-px text-[10px] font-medium text-slate-500 dark:border-slate-700/80 dark:bg-slate-800/70 dark:text-slate-400"
                                    >
                                      {compactEnum}
                                    </span>
                                  )}
                                </div>
                              </td>
                              <td
                                className="font-mono-num px-3 py-2 text-right text-slate-500 dark:text-slate-400"
                                title={formatExactNumber(variant.events)}
                              >
                                {formatCompactNumber(variant.events)}
                              </td>
                              <td
                                className="font-mono-num px-3 py-2 text-right font-medium text-slate-700 dark:text-slate-300"
                                title={formatExactNumber(vBaseInput)}
                              >
                                {formatCompactNumber(vBaseInput)}
                              </td>
                              <td
                                className="font-mono-num px-3 py-2 text-right font-medium text-emerald-700/90 dark:text-emerald-400/90"
                                title={formatExactNumber(variant.cached_tokens)}
                              >
                                {formatCompactNumber(variant.cached_tokens)}
                              </td>
                              <td
                                className="font-mono-num px-3 py-2 text-right text-slate-500 dark:text-slate-400"
                                title={formatExactNumber(variant.cache_creation_tokens)}
                              >
                                {formatCompactNumber(variant.cache_creation_tokens)}
                              </td>
                              <td
                                className="font-mono-num px-3 py-2 text-right text-slate-600 dark:text-slate-300"
                                title={formatExactNumber(variant.output_tokens)}
                              >
                                {formatCompactNumber(variant.output_tokens)}
                              </td>
                              <td className="font-mono-num px-3 py-2 text-right text-slate-400 dark:text-slate-600">
                                —
                              </td>
                              <td className="px-3 py-2 text-right">
                                <span className="font-mono-num font-medium text-slate-600 dark:text-slate-300">
                                  {formatPercent(vHitRate)}
                                </span>
                              </td>
                              <td className="font-mono-num px-3 py-2 text-right">
                                <span
                                  data-testid="model-variant-last-seen"
                                  title={variant.last_seen || undefined}
                                  aria-label={
                                    variant.last_seen
                                      ? `${t("tables.variant_last_seen")}: ${variant.last_seen}`
                                      : undefined
                                  }
                                  className="inline-flex items-center justify-end gap-1 whitespace-nowrap text-[10px] text-slate-500 dark:text-slate-400"
                                >
                                  <Clock
                                    className="h-3 w-3 shrink-0 text-slate-400 dark:text-slate-500"
                                    aria-hidden="true"
                                  />
                                  <span>{formatVariantLastSeen(variant.last_seen)}</span>
                                </span>
                              </td>
                              <td className="py-2 pr-5 pl-3 text-right">
                                <div className="inline-flex flex-col items-end gap-1">
                                  <span className="font-mono-num font-medium text-slate-800 dark:text-slate-200">
                                    {formatCost(variant.cost_usd, currency)}
                                  </span>
                                  <div
                                    className="h-1 w-14 overflow-hidden rounded-full bg-slate-200/80 dark:bg-slate-800"
                                    aria-hidden="true"
                                  >
                                    <div
                                      style={{
                                        width: `${Math.min(100, Math.max(vCostSharePct > 0 ? 3 : 0, vCostSharePct))}%`,
                                      }}
                                      className="h-full rounded-full bg-violet-500/80 dark:bg-violet-400/80"
                                    />
                                  </div>
                                </div>
                              </td>
                            </tr>
                          );
                        })}
                    </React.Fragment>
                  );
                })
              )}
            </tbody>
          </table>
          {remainingModels > 0 && (
            <div ref={modelsSentinelRef} className="h-1 w-full" aria-hidden="true" />
          )}
        </div>

        {flattenedModels.length > PAGE_SIZE && (
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-slate-100 bg-slate-50/60 px-5 py-2.5 text-xs dark:border-slate-800 dark:bg-slate-900/70">
            <span className="font-mono-num text-[11px] text-slate-500 dark:text-slate-400">
              {t("tables.showing_cap", {
                shown: visibleModels.length,
                total: flattenedModels.length,
              })}
            </span>
            <div className="flex items-center gap-2">
              {visibleModels.length > PAGE_SIZE && (
                <button
                  type="button"
                  onClick={() => setVisibleModelCount(PAGE_SIZE)}
                  className="rounded-md border border-slate-200 bg-white px-2.5 py-1 text-[11px] font-semibold text-slate-700 transition-colors hover:border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
                >
                  {t("tables.show_less", { count: PAGE_SIZE })}
                </button>
              )}
              {remainingModels > 0 && (
                <button
                  type="button"
                  data-testid="models-load-more"
                  onClick={() =>
                    setVisibleModelCount((prev) =>
                      Math.min(flattenedModels.length, prev + PAGE_STEP)
                    )
                  }
                  className="rounded-md border border-slate-200 bg-white px-2.5 py-1 text-[11px] font-semibold text-slate-700 transition-colors hover:border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
                >
                  {remainingModels <= PAGE_STEP
                    ? t("tables.show_all", { count: flattenedModels.length })
                    : t("tables.load_more", {
                        step: Math.min(PAGE_STEP, remainingModels),
                        remaining: remainingModels,
                      })}
                </button>
              )}
            </div>
          </div>
        )}
      </section>

      {/* 2. Project Workspace Attribution Table */}
      <section className="overflow-hidden rounded-xl border border-slate-200/90 bg-white shadow-[0_1px_2px_rgba(15,23,42,0.03)] dark:border-slate-800 dark:bg-slate-900 dark:shadow-none">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-100 px-5 py-4 dark:border-slate-800">
          <div>
            <div className="text-[11px] font-semibold tracking-wider text-slate-400 uppercase dark:text-slate-500">
              {t("tables.projects_sub")}
            </div>
            <h3 className="mt-0.5 text-sm font-semibold text-slate-900 dark:text-slate-100">
              {t("tables.projects_title")}
            </h3>
          </div>
          <span className="font-mono-num rounded-md bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-slate-800 dark:text-slate-300">
            {t("tables.projects_count", { period: windowLabel, count: filteredProjects.length })}
          </span>
        </div>

        <div ref={projectsScrollRef} className="max-h-[580px] overflow-auto">
          <table className="w-full border-collapse text-left text-xs">
            <thead>
              <tr className="border-b border-slate-100 bg-slate-50/95 text-[10px] font-semibold tracking-wider text-slate-400 uppercase dark:border-slate-800 dark:bg-slate-900/95 dark:text-slate-500">
                <th
                  aria-sort={
                    projectSortKey === "project"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 py-2.5 pr-3 pl-5 backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_project")}
                    active={projectSortKey === "project"}
                    dir={projectSortDir}
                    align="left"
                    onClick={() => toggleProjectSort("project")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "events"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_events")}
                    active={projectSortKey === "events"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("events")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "base_input"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_base_input")}
                    active={projectSortKey === "base_input"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("base_input")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "cached"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_cached")}
                    active={projectSortKey === "cached"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("cached")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "output"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_output")}
                    active={projectSortKey === "output"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("output")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "cache"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_hit_rate")}
                    active={projectSortKey === "cache"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("cache")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "share"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 px-3 py-2.5 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_share")}
                    active={projectSortKey === "share"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("share")}
                  />
                </th>
                <th
                  aria-sort={
                    projectSortKey === "cost"
                      ? projectSortDir === "asc"
                        ? "ascending"
                        : "descending"
                      : "none"
                  }
                  className="sticky top-0 z-10 bg-slate-50/95 py-2.5 pr-5 pl-3 text-right backdrop-blur-xs dark:bg-slate-900/95"
                >
                  <SortHeaderButton
                    label={t("tables.col_cost")}
                    active={projectSortKey === "cost"}
                    dir={projectSortDir}
                    onClick={() => toggleProjectSort("cost")}
                  />
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
              {isHydratingDetails && !projects ? (
                Array.from({ length: 3 }).map((_, idx) => (
                  <tr key={idx} className="animate-pulse">
                    <td className="py-3.5 pr-3 pl-5">
                      <div className="h-4 w-40 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-10 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-12 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="px-3 py-3.5">
                      <div className="ml-auto h-3.5 w-16 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                    <td className="py-3.5 pr-5 pl-3">
                      <div className="ml-auto h-4 w-14 rounded bg-slate-100 dark:bg-slate-800" />
                    </td>
                  </tr>
                ))
              ) : visibleProjects.length === 0 ? (
                <tr>
                  <td
                    colSpan={8}
                    className="py-10 text-center text-xs text-slate-400 dark:text-slate-500"
                  >
                    {t("tables.empty_projects")}
                  </td>
                </tr>
              ) : (
                visibleProjects.map((proj) => {
                  const baseInput = calcBaseInput(
                    proj.input_tokens,
                    proj.cached_tokens,
                    proj.cache_creation_tokens
                  );
                  const costSharePct =
                    totalProjectCost > 0 ? (proj.total_cost / totalProjectCost) * 100 : 0;

                  return (
                    <tr
                      key={proj.project}
                      data-testid="project-attribution-row"
                      className="transition-colors hover:bg-slate-50/80 dark:hover:bg-slate-800/50"
                    >
                      <td className="py-3 pr-3 pl-5">
                        <div className="flex items-center gap-2.5">
                          <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md border border-slate-200 bg-slate-50 text-slate-600 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-300">
                            <FolderGit2 className="h-3.5 w-3.5" />
                          </div>
                          <span className="font-mono-num font-semibold text-slate-900 dark:text-slate-100">
                            {proj.project}
                          </span>
                        </div>
                      </td>
                      <td className="font-mono-num px-3 py-3 text-right text-slate-500 dark:text-slate-400">
                        {formatCompactNumber(proj.events)}
                      </td>
                      <td
                        className="font-mono-num px-3 py-3 text-right font-medium text-slate-800 dark:text-slate-200"
                        title={formatExactNumber(baseInput)}
                      >
                        {formatCompactNumber(baseInput)}
                      </td>
                      <td
                        className="font-mono-num px-3 py-3 text-right font-medium text-emerald-700 dark:text-emerald-400"
                        title={formatExactNumber(proj.cached_tokens)}
                      >
                        {formatCompactNumber(proj.cached_tokens)}
                      </td>
                      <td
                        className="font-mono-num px-3 py-3 text-right text-slate-700 dark:text-slate-300"
                        title={formatExactNumber(proj.output_tokens)}
                      >
                        {formatCompactNumber(proj.output_tokens)}
                      </td>
                      <td className="font-mono-num px-3 py-3 text-right font-medium text-slate-700 dark:text-slate-300">
                        {formatPercent(proj.cache_hit_rate)}
                      </td>
                      <td className="px-3 py-3 text-right">
                        <div className="inline-flex items-center justify-end gap-2">
                          <div className="h-1.5 w-14 overflow-hidden rounded-full bg-slate-100 dark:bg-slate-800">
                            <div
                              style={{ width: `${Math.min(100, costSharePct)}%` }}
                              className="h-full rounded-full bg-slate-800 dark:bg-sky-400"
                            />
                          </div>
                          <span className="font-mono-num w-10 text-right text-slate-500 dark:text-slate-400">
                            {costSharePct.toFixed(0)}%
                          </span>
                        </div>
                      </td>
                      <td className="font-mono-num py-3 pr-5 pl-3 text-right font-semibold text-slate-900 dark:text-slate-100">
                        {formatCost(proj.total_cost, currency)}
                      </td>
                    </tr>
                  );
                })
              )}
            </tbody>
          </table>
          {remainingProjects > 0 && (
            <div ref={projectsSentinelRef} className="h-1 w-full" aria-hidden="true" />
          )}
        </div>

        {filteredProjects.length > PAGE_SIZE && (
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-slate-100 bg-slate-50/60 px-5 py-2.5 text-xs dark:border-slate-800 dark:bg-slate-900/70">
            <span className="font-mono-num text-[11px] text-slate-500 dark:text-slate-400">
              {t("tables.showing_cap", {
                shown: visibleProjects.length,
                total: filteredProjects.length,
              })}
            </span>
            <div className="flex items-center gap-2">
              {visibleProjects.length > PAGE_SIZE && (
                <button
                  type="button"
                  onClick={() => setVisibleProjectCount(PAGE_SIZE)}
                  className="rounded-md border border-slate-200 bg-white px-2.5 py-1 text-[11px] font-semibold text-slate-700 transition-colors hover:border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
                >
                  {t("tables.show_less", { count: PAGE_SIZE })}
                </button>
              )}
              {remainingProjects > 0 && (
                <button
                  type="button"
                  data-testid="projects-load-more"
                  onClick={() =>
                    setVisibleProjectCount((prev) =>
                      Math.min(filteredProjects.length, prev + PAGE_STEP)
                    )
                  }
                  className="rounded-md border border-slate-200 bg-white px-2.5 py-1 text-[11px] font-semibold text-slate-700 transition-colors hover:border-slate-300 hover:bg-slate-100 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200 dark:hover:bg-slate-700"
                >
                  {remainingProjects <= PAGE_STEP
                    ? t("tables.show_all", { count: filteredProjects.length })
                    : t("tables.load_more", {
                        step: Math.min(PAGE_STEP, remainingProjects),
                        remaining: remainingProjects,
                      })}
                </button>
              )}
            </div>
          </div>
        )}
      </section>
    </div>
  );
});
