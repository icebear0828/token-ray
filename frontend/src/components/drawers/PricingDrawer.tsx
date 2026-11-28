import React, { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Check, CheckCircle2, Plus, Search } from "lucide-react";
import { fetchPricing, savePricing } from "../../api/client";
import { PricingEntry } from "../../types/telemetry";
import {
  DRAWER_CARD_CLASS,
  DRAWER_EMPTY_CLASS,
  DRAWER_INPUT_CLASS,
  DRAWER_PANEL_CLASS,
  DRAWER_PRIMARY_BTN_CLASS,
  DRAWER_SECONDARY_BTN_CLASS,
} from "./drawerStyles";

interface PricingDrawerProps {
  onDataMutated: () => void;
}

type NumericPricingField = keyof Omit<PricingEntry, "model">;

const PRICING_PAGE_SIZE = 30;
const PRICING_PAGE_STEP = 30;

const PRICING_FIELDS: ReadonlyArray<{ field: NumericPricingField; labelKey: string }> = [
  { field: "input_price_per_m", labelKey: "pricing.input_m" },
  { field: "cached_price_per_m", labelKey: "pricing.cached_m" },
  { field: "cache_creation_price_per_m", labelKey: "pricing.write_m" },
  { field: "output_price_per_m", labelKey: "pricing.output_m" },
];

type PricingFieldLabels = Record<NumericPricingField, string>;

interface PricingRowCardProps {
  entry: PricingEntry;
  labels: PricingFieldLabels;
  onFieldChange: (model: string, field: NumericPricingField, raw: string) => void;
}

const PricingRowCard = React.memo(function PricingRowCard({
  entry,
  labels,
  onFieldChange,
}: PricingRowCardProps) {
  return (
    <div data-testid="pricing-model-card" className={`${DRAWER_CARD_CLASS} p-3.5`}>
      <div className="mb-2.5 flex items-center justify-between gap-2">
        <span className="font-mono-num text-xs font-semibold text-slate-900 dark:text-slate-100">
          {entry.model}
        </span>
      </div>

      <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
        {PRICING_FIELDS.map(({ field }) => {
          const inputId = `pricing-${entry.model}-${field}`;
          return (
            <div key={field}>
              <label
                htmlFor={inputId}
                className="block text-[10px] font-medium text-slate-400 dark:text-slate-500"
              >
                {labels[field]}
              </label>
              <input
                id={inputId}
                type="number"
                step="0.01"
                value={entry[field]}
                onChange={(event) => onFieldChange(entry.model, field, event.target.value)}
                className={`font-mono-num mt-1 w-full ${DRAWER_INPUT_CLASS}`}
              />
            </div>
          );
        })}
      </div>
    </div>
  );
});

const emptyPricingEntry = (model: string): PricingEntry => ({
  model,
  input_price_per_m: 0,
  cached_price_per_m: 0,
  cache_creation_price_per_m: 0,
  output_price_per_m: 0,
});

export const PricingDrawer: React.FC<PricingDrawerProps> = ({ onDataMutated }) => {
  const { t } = useTranslation();
  const [pricingList, setPricingList] = useState<PricingEntry[]>([]);
  const [isLoading, setIsLoading] = useState<boolean>(true);
  const [searchQuery, setSearchQuery] = useState<string>("");
  const deferredSearch = useDeferredValue(searchQuery);
  const [visibleCount, setVisibleCount] = useState<number>(PRICING_PAGE_SIZE);
  const [newModelName, setNewModelName] = useState("");
  const [pricingSaving, setPricingSaving] = useState(false);
  const [pricingSaved, setPricingSaved] = useState(false);
  const savedTimerRef = useRef<number | null>(null);
  const sentinelRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    let cancelled = false;
    setIsLoading(true);
    fetchPricing()
      .then((list) => {
        if (!cancelled) {
          // Sort once on initial load; edits preserve order and newly added models stay at top.
          setPricingList([...list].sort((a, b) => a.model.localeCompare(b.model)));
        }
      })
      .catch(() => undefined)
      .finally(() => {
        if (!cancelled) setIsLoading(false);
      });

    return () => {
      cancelled = true;
      if (savedTimerRef.current !== null) {
        window.clearTimeout(savedTimerRef.current);
      }
    };
  }, []);

  useEffect(() => {
    setVisibleCount(PRICING_PAGE_SIZE);
  }, [deferredSearch]);

  const fieldLabels = useMemo<PricingFieldLabels>(
    () => ({
      input_price_per_m: t("pricing.input_m"),
      cached_price_per_m: t("pricing.cached_m"),
      cache_creation_price_per_m: t("pricing.write_m"),
      output_price_per_m: t("pricing.output_m"),
    }),
    [t]
  );

  const filteredPricing = useMemo(() => {
    const q = deferredSearch.trim().toLowerCase();
    if (!q) return pricingList;
    return pricingList.filter((entry) => entry.model.toLowerCase().includes(q));
  }, [pricingList, deferredSearch]);

  const visiblePricing = useMemo(
    () => filteredPricing.slice(0, visibleCount),
    [filteredPricing, visibleCount]
  );

  const remainingCount = Math.max(0, filteredPricing.length - visiblePricing.length);

  useEffect(() => {
    const el = sentinelRef.current;
    if (!el || remainingCount <= 0 || typeof IntersectionObserver === "undefined") return;
    const root = el.closest("[data-drawer-scroll-container]");
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setVisibleCount((prev) => Math.min(filteredPricing.length, prev + PRICING_PAGE_STEP));
        }
      },
      { root: root instanceof Element ? root : null, rootMargin: "120px" }
    );
    observer.observe(el);
    return () => observer.disconnect();
  }, [remainingCount, filteredPricing.length]);

  const handlePricingChange = useCallback(
    (model: string, field: NumericPricingField, raw: string) => {
      const value = parseFloat(raw);
      const sanitized = Number.isFinite(value) ? Math.max(0, value) : 0;
      setPricingList((prev) =>
        prev.map((item) => (item.model === model ? { ...item, [field]: sanitized } : item))
      );
    },
    []
  );

  const handleAddModel = () => {
    const model = newModelName.trim();
    if (!model) return;
    if (pricingList.some((entry) => entry.model === model)) return;
    setPricingList((prev) => [emptyPricingEntry(model), ...prev]);
    setNewModelName("");
  };

  const handleSavePricing = async () => {
    setPricingSaving(true);
    try {
      await savePricing(pricingList);
      setPricingSaved(true);
      onDataMutated();
      if (savedTimerRef.current !== null) {
        window.clearTimeout(savedTimerRef.current);
      }
      savedTimerRef.current = window.setTimeout(() => setPricingSaved(false), 2200);
    } finally {
      setPricingSaving(false);
    }
  };

  const nextStepCount = Math.min(PRICING_PAGE_STEP, remainingCount);

  return (
    <div className="space-y-4">
      <div className={`${DRAWER_PANEL_CLASS} p-3.5`}>
        <label
          htmlFor="pricing-add-model-input"
          className="block text-[11px] font-semibold text-slate-500 dark:text-slate-400"
        >
          {t("pricing.add_model")}
        </label>
        <div className="mt-1.5 flex gap-2">
          <input
            id="pricing-add-model-input"
            type="text"
            value={newModelName}
            onChange={(event) => setNewModelName(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter") handleAddModel();
            }}
            placeholder={t("pricing.model_placeholder")}
            className={`font-mono-num flex-1 ${DRAWER_INPUT_CLASS}`}
          />
          <button type="button" onClick={handleAddModel} className={DRAWER_PRIMARY_BTN_CLASS}>
            <Plus className="h-3.5 w-3.5" />
            {t("pricing.add_btn")}
          </button>
        </div>
      </div>

      {/* Search & Count Strip */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="relative flex-1 min-w-[180px]">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-slate-400 dark:text-slate-500" />
          <input
            type="text"
            data-testid="pricing-search-input"
            value={searchQuery}
            onChange={(event) => setSearchQuery(event.target.value)}
            placeholder={t("pricing.search_placeholder")}
            className={`w-full pl-8 ${DRAWER_INPUT_CLASS}`}
          />
        </div>
        {!isLoading && pricingList.length > 0 && (
          <span className="font-mono-num text-[11px] text-slate-500 dark:text-slate-400">
            {t("pricing.showing_count", {
              shown: visiblePricing.length,
              total: filteredPricing.length,
            })}
          </span>
        )}
      </div>

      {isLoading ? (
        <div className="space-y-3" data-testid="pricing-loading-skeleton">
          <div className="h-24 animate-pulse rounded-xl bg-slate-100 dark:bg-slate-800" />
          <div className="h-24 animate-pulse rounded-xl bg-slate-100 dark:bg-slate-800" />
          <div className="h-24 animate-pulse rounded-xl bg-slate-100 dark:bg-slate-800" />
        </div>
      ) : pricingList.length === 0 ? (
        <div className={DRAWER_EMPTY_CLASS}>{t("pricing.no_entries")}</div>
      ) : visiblePricing.length === 0 ? (
        <div className={DRAWER_EMPTY_CLASS}>{t("pricing.no_matches")}</div>
      ) : (
        <div className="space-y-3">
          {visiblePricing.map((entry) => (
            <PricingRowCard
              key={entry.model}
              entry={entry}
              labels={fieldLabels}
              onFieldChange={handlePricingChange}
            />
          ))}

          {remainingCount > 0 && (
            <div className="flex flex-col items-center gap-2 pt-1">
              <div ref={sentinelRef} className="h-1 w-full" aria-hidden="true" />
              <button
                type="button"
                data-testid="pricing-load-more"
                onClick={() =>
                  setVisibleCount((prev) =>
                    Math.min(filteredPricing.length, prev + PRICING_PAGE_STEP)
                  )
                }
                className={`w-full ${DRAWER_SECONDARY_BTN_CLASS}`}
              >
                {t("pricing.load_more", { step: nextStepCount, remaining: remainingCount })}
              </button>
            </div>
          )}
        </div>
      )}

      <div className="sticky bottom-0 flex items-center justify-between border-t border-slate-100 dark:border-slate-800 bg-white dark:bg-slate-900 pt-4">
        {pricingSaved ? (
          <span className="inline-flex items-center gap-1.5 text-xs font-medium text-emerald-600 dark:text-emerald-400">
            <CheckCircle2 className="h-4 w-4" />
            {t("pricing.saved_toast")}
          </span>
        ) : (
          <span />
        )}
        <button
          type="button"
          disabled={pricingSaving || isLoading}
          onClick={handleSavePricing}
          className={`${DRAWER_PRIMARY_BTN_CLASS} gap-1.5 px-4 py-2`}
        >
          <Check className="h-3.5 w-3.5" />
          {t("pricing.save_btn")}
        </button>
      </div>
    </div>
  );
};
