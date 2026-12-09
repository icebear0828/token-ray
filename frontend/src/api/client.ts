import {
  AppConfig,
  BucketGranularity,
  DailyCostPoint,
  DashboardData,
  DeviceSummary,
  HeatmapPoint,
  InstalledPlugin,
  LANSelfResponse,
  LanPeer,
  ModelStats,
  ModelVariant,
  PeriodStats,
  PluginIndexEntry,
  PluginManifest,
  PricingEntry,
  ProjectStat,
  SourceDescriptor,
  SourceStats,
  TIME_WINDOWS,
  ToolSharePoint,
} from "../types/telemetry";

const num = (value: unknown): number => {
  const n = typeof value === "number" ? value : Number(value);
  return Number.isFinite(n) ? n : 0;
};

const str = (value: unknown, fallback = ""): string => {
  return typeof value === "string" && value.trim() !== "" ? value : fallback;
};

const record = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === "object" ? (value as Record<string, unknown>) : {};

const ETAG_CACHE_LIMIT = 64;
const REQUEST_TIMEOUT_MS = 20_000;

interface EtagCacheEntry {
  etag: string;
  payload: unknown;
}

interface NormalizedStatsCacheEntry {
  etag: string;
  data: DashboardData;
}

interface RequestJsonResult<T> {
  payload: T;
  etag: string | null;
  notModified: boolean;
}

export interface StatsFetchResult {
  data: DashboardData;
  etag: string | null;
  notModified: boolean;
}

const etagCache = new Map<string, EtagCacheEntry>();
const statsNormalizedCache = new Map<string, NormalizedStatsCacheEntry>();

const rememberEtag = (url: string, etag: string, payload: unknown): void => {
  etagCache.delete(url);
  etagCache.set(url, { etag, payload });
  while (etagCache.size > ETAG_CACHE_LIMIT) {
    const oldest = etagCache.keys().next().value;
    if (oldest === undefined) break;
    etagCache.delete(oldest);
  }
};

const rememberNormalizedStats = (url: string, etag: string, data: DashboardData): void => {
  statsNormalizedCache.delete(url);
  statsNormalizedCache.set(url, { etag, data });
  while (statsNormalizedCache.size > ETAG_CACHE_LIMIT) {
    const oldest = statsNormalizedCache.keys().next().value;
    if (oldest === undefined) break;
    statsNormalizedCache.delete(oldest);
  }
};

export function clearStatsClientCache(): void {
  etagCache.clear();
  statsNormalizedCache.clear();
}

async function requestJsonWithMeta<T>(
  url: string,
  init?: RequestInit
): Promise<RequestJsonResult<T>> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), REQUEST_TIMEOUT_MS);
  const externalSignal = init?.signal;
  const abortFromExternal = () => controller.abort();
  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort();
    } else {
      externalSignal.addEventListener("abort", abortFromExternal, { once: true });
    }
  }
  const method = (init?.method ?? "GET").toUpperCase();
  const isGet = method === "GET";
  const cached = isGet ? etagCache.get(url) : undefined;
  const headers = new Headers(init?.headers);
  if (!headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  if (cached && !headers.has("If-None-Match")) {
    headers.set("If-None-Match", cached.etag);
  }

  try {
    const res = await fetch(url, {
      ...init,
      signal: controller.signal,
      headers,
    });
    if (isGet && res.status === 304 && cached) {
      const nextEtag = res.headers.get("ETag") || cached.etag;
      rememberEtag(url, nextEtag, cached.payload);
      return { payload: cached.payload as T, etag: nextEtag, notModified: true };
    }
    if (!res.ok) {
      const body = await res.text().catch(() => "");
      throw new Error(`HTTP ${res.status}${body ? `: ${body}` : ""}`);
    }
    const contentType = res.headers.get("content-type") ?? "";
    if (!contentType.includes("application/json")) {
      return { payload: null as T, etag: res.headers.get("ETag"), notModified: false };
    }
    const text = await res.text();
    if (!text || text.trim() === "") {
      return { payload: null as T, etag: res.headers.get("ETag"), notModified: false };
    }
    const payload = JSON.parse(text) as T;
    const etag = res.headers.get("ETag");
    if (isGet && res.status === 200) {
      if (etag) {
        rememberEtag(url, etag, payload);
      } else {
        etagCache.delete(url);
      }
    }
    return { payload, etag, notModified: false };
  } finally {
    clearTimeout(timer);
    externalSignal?.removeEventListener("abort", abortFromExternal);
  }
}

async function requestJson<T>(url: string, init?: RequestInit): Promise<T> {
  const { payload } = await requestJsonWithMeta<T>(url, init);
  return payload;
}

const normalizePeriod = (raw: unknown): PeriodStats => {
  const p = record(raw);
  return {
    label: str(p.label, "UNKNOWN"),
    input_tokens: num(p.input_tokens),
    cached_tokens: num(p.cached_tokens),
    cache_creation_tokens: num(p.cache_creation_tokens),
    output_tokens: num(p.output_tokens),
    timed_output_tokens: num(p.timed_output_tokens),
    duration_ms: num(p.duration_ms),
    timed_events: num(p.timed_events),
    cost: num(p.cost),
    cache_hit_rate: num(p.cache_hit_rate),
  };
};

const normalizeVariant = (raw: unknown): ModelVariant => {
  const v = record(raw);
  const rawModel = typeof v.raw_model === "string" ? v.raw_model.trim() : "";
  const modelEnum =
    typeof v.model_enum === "string" && v.model_enum.trim() !== ""
      ? v.model_enum.trim()
      : undefined;
  const lastSeen = typeof v.last_seen === "string" ? v.last_seen.trim() : "";
  return {
    raw_model: rawModel,
    ...(modelEnum ? { model_enum: modelEnum } : {}),
    events: num(v.events),
    input_tokens: num(v.input_tokens),
    cached_tokens: num(v.cached_tokens),
    cache_creation_tokens: num(v.cache_creation_tokens),
    output_tokens: num(v.output_tokens),
    cost_usd: num(v.cost_usd),
    last_seen: lastSeen,
  };
};

const normalizeModel = (raw: unknown): ModelStats => {
  const m = record(raw);
  const rawVariants = Array.isArray(m.variants) ? m.variants : [];
  const variants = rawVariants.length > 0 ? rawVariants.map(normalizeVariant) : undefined;
  return {
    model: str(m.model, "unknown"),
    events: num(m.events),
    input_tokens: num(m.input_tokens),
    cached_tokens: num(m.cached_tokens),
    cache_creation_tokens: num(m.cache_creation_tokens),
    output_tokens: num(m.output_tokens),
    timed_output_tokens: num(m.timed_output_tokens),
    duration_ms: num(m.duration_ms),
    timed_events: num(m.timed_events),
    total_cost: num(m.total_cost),
    cache_hit_rate: num(m.cache_hit_rate),
    input_price_per_m: num(m.input_price_per_m),
    cached_price_per_m: num(m.cached_price_per_m),
    cache_creation_price_per_m: num(m.cache_creation_price_per_m),
    output_price_per_m: num(m.output_price_per_m),
    ...(variants ? { variants } : {}),
  };
};

const normalizeSource = (raw: unknown): SourceStats => {
  const s = record(raw);
  const models = Array.isArray(s.models) ? s.models : [];
  return {
    name: str(s.name, "Unknown"),
    total_input: num(s.total_input),
    total_cached: num(s.total_cached),
    total_cache_creation: num(s.total_cache_creation),
    total_output: num(s.total_output),
    timed_output_tokens: num(s.timed_output_tokens),
    duration_ms: num(s.duration_ms),
    timed_events: num(s.timed_events),
    total_cost: num(s.total_cost),
    total_events: num(s.total_events),
    cache_hit_rate: num(s.cache_hit_rate),
    models: models.map(normalizeModel),
  };
};

const normalizeProject = (raw: unknown): ProjectStat => {
  const p = record(raw);
  return {
    project: str(p.project, "Default"),
    events: num(p.events),
    input_tokens: num(p.input_tokens),
    cached_tokens: num(p.cached_tokens),
    cache_creation_tokens: num(p.cache_creation_tokens),
    output_tokens: num(p.output_tokens),
    timed_output_tokens: num(p.timed_output_tokens),
    duration_ms: num(p.duration_ms),
    timed_events: num(p.timed_events),
    total_cost: num(p.total_cost),
    cache_hit_rate: num(p.cache_hit_rate),
  };
};

const normalizeGranularity = (value: unknown): BucketGranularity => {
  return value === "hourly" || value === "monthly" ? value : "daily";
};

export const normalizeDashboardData = (raw: unknown): DashboardData => {
  const root = record(raw);
  const charts = record(root.charts);
  const dailyCosts = Array.isArray(charts.daily_costs) ? charts.daily_costs : [];
  const heatmap = Array.isArray(charts.calendar_heatmap) ? charts.calendar_heatmap : [];
  const toolShare = Array.isArray(charts.tool_share) ? charts.tool_share : [];
  const sources = Array.isArray(root.sources) ? root.sources : [];
  const devices = Array.isArray(root.devices) ? root.devices : [];
  const projects = Array.isArray(root.projects) ? root.projects : [];

  return {
    periods: (Array.isArray(root.periods) ? root.periods : []).map(normalizePeriod),
    charts: {
      granularity: normalizeGranularity(charts.granularity),
      daily_costs: dailyCosts.map((rawPoint): DailyCostPoint => {
        const p = record(rawPoint);
        return { date: str(p.date), cost: num(p.cost), tokens: num(p.tokens) };
      }),
      calendar_heatmap: heatmap.map((rawPoint): HeatmapPoint => {
        const p = record(rawPoint);
        return {
          date: str(p.date),
          tokens: num(p.tokens),
          cost: num(p.cost),
          events: num(p.events),
        };
      }),
      tool_share: toolShare.map((rawPoint): ToolSharePoint => {
        const p = record(rawPoint);
        return {
          source: str(p.source, "Unknown"),
          tokens: num(p.tokens),
          total_cost: num(p.total_cost),
          events: num(p.events),
        };
      }),
    },
    sources: sources.map(normalizeSource),
    devices: devices.map((rawDevice) => {
      const d = record(rawDevice);
      const id = str(d.id, str(rawDevice, "local"));
      return { id, display_name: str(d.display_name, id) };
    }),
    projects: projects.map(normalizeProject),
    is_paused: Boolean(root.is_paused),
  };
};

export async function fetchStatsWithMeta(
  params: {
    device: string;
    source: string;
    period: string;
    detail: "summary" | "details";
  },
  options?: { signal?: AbortSignal }
): Promise<StatsFetchResult> {
  const qs = new URLSearchParams({
    device: params.device || "all",
    source: params.source || "",
    period: params.period,
    detail: params.detail,
  });
  const url = `/api/stats?${qs.toString()}`;
  const res = await requestJsonWithMeta<unknown>(url, {
    signal: options?.signal,
  });
  if (res.notModified) {
    const cachedNormalized = statsNormalizedCache.get(url);
    if (cachedNormalized) {
      const nextEtag = res.etag ?? cachedNormalized.etag;
      rememberNormalizedStats(url, nextEtag, cachedNormalized.data);
      return { data: cachedNormalized.data, etag: nextEtag, notModified: true };
    }
  }
  if (res.payload === null) {
    throw new Error("Dashboard returned an empty or non-JSON response");
  }
  const data = normalizeDashboardData(res.payload);
  if (res.etag) {
    rememberNormalizedStats(url, res.etag, data);
  } else {
    statsNormalizedCache.delete(url);
  }
  return { data, etag: res.etag, notModified: res.notModified };
}

export async function fetchStats(
  params: {
    device: string;
    source: string;
    period: string;
    detail: "summary" | "details";
  },
  options?: { signal?: AbortSignal }
): Promise<DashboardData> {
  const res = await fetchStatsWithMeta(params, options);
  return res.data;
}

export async function togglePause(): Promise<{ is_paused: boolean }> {
  const res = await requestJson<{ is_paused: boolean }>("/api/pause", { method: "POST" });
  return { is_paused: Boolean(res?.is_paused) };
}

export async function fetchLanStatus(): Promise<{ enabled: boolean }> {
  const res = await requestJson<{ enabled: boolean }>("/api/lan/status");
  return { enabled: Boolean(res?.enabled) };
}

export async function fetchLanScan(): Promise<{ peer_infos: LanPeer[] }> {
  const res = await requestJson<{ peer_infos?: LanPeer[]; peers?: string[] }>("/api/lan/scan");
  if (Array.isArray(res?.peer_infos)) {
    return { peer_infos: res.peer_infos };
  }
  if (Array.isArray(res?.peers)) {
    return { peer_infos: res.peers.map((id) => ({ id })) };
  }
  return { peer_infos: [] };
}

export async function fetchLANSelf(): Promise<LANSelfResponse> {
  const res = await requestJson<LANSelfResponse>("/api/lan/self");
  return { device_id: str(res?.device_id), http_port: res?.http_port };
}

export async function joinLan(): Promise<void> {
  await requestJson<unknown>("/api/lan/join", { method: "POST" });
}

export async function leaveLan(): Promise<void> {
  await requestJson<unknown>("/api/lan/leave", { method: "POST" });
}

const normalizePricing = (raw: unknown): PricingEntry => {
  const p = record(raw);
  return {
    model: str(p.model, "unknown"),
    input_price_per_m: num(p.input_price_per_m),
    cached_price_per_m: num(p.cached_price_per_m),
    cache_creation_price_per_m: num(p.cache_creation_price_per_m),
    output_price_per_m: num(p.output_price_per_m),
  };
};

export async function fetchPricing(): Promise<PricingEntry[]> {
  const res = await requestJson<unknown>("/api/pricing");
  return Array.isArray(res) ? res.map(normalizePricing) : [];
}

export async function savePricing(entries: PricingEntry[]): Promise<void> {
  await requestJson<unknown>("/api/pricing", {
    method: "PUT",
    body: JSON.stringify(entries.map(normalizePricing)),
  });
}

const normalizeConfig = (raw: unknown): AppConfig => {
  const c = record(raw);
  return {
    auto_start: Boolean(c.auto_start),
    extra_watch_dirs: Array.isArray(c.extra_watch_dirs) ? c.extra_watch_dirs.map(String) : [],
    enable_lan: c.enable_lan === undefined ? true : Boolean(c.enable_lan),
    extra_peer_hosts: Array.isArray(c.extra_peer_hosts) ? c.extra_peer_hosts.map(String) : [],
    tailscale_discovery: c.tailscale_discovery === undefined ? true : Boolean(c.tailscale_discovery),
    disabled_plugins: Array.isArray(c.disabled_plugins) ? c.disabled_plugins.map(String) : [],
    plugin_index_url: str(c.plugin_index_url),
  };
};

export async function fetchConfig(): Promise<AppConfig> {
  const res = await requestJson<unknown>("/api/config");
  return normalizeConfig(res);
}

export async function saveConfig(cfg: AppConfig): Promise<void> {
  await requestJson<unknown>("/api/config", {
    method: "PUT",
    body: JSON.stringify(cfg),
  });
}

export async function fetchDevices(): Promise<DeviceSummary[]> {
  const res = await requestJson<unknown>("/api/devices");
  if (!Array.isArray(res)) return [];
  return res.map((rawDevice) => {
    const d = record(rawDevice);
    const id = str(d.id, "unknown");
    return {
      id,
      display_name: str(d.display_name, id),
      events: num(d.events),
      input_tokens: num(d.input_tokens),
      cached_tokens: num(d.cached_tokens),
      cache_creation_tokens: num(d.cache_creation_tokens),
      output_tokens: num(d.output_tokens),
      total_cost: num(d.total_cost),
      first_seen: str(d.first_seen),
      last_seen: str(d.last_seen),
    };
  });
}

export async function softDeleteDevice(deviceId: string): Promise<void> {
  const qs = new URLSearchParams({ device_id: deviceId });
  await requestJson<unknown>(`/api/devices?${qs.toString()}`, { method: "DELETE" });
}

export async function setDeviceAlias(deviceId: string, displayName: string): Promise<void> {
  await requestJson<unknown>("/api/device-alias", {
    method: "POST",
    body: JSON.stringify({ device_id: deviceId, display_name: displayName }),
  });
}

export async function deleteDeviceAlias(deviceId: string): Promise<void> {
  const qs = new URLSearchParams({ device_id: deviceId });
  await requestJson<unknown>(`/api/device-alias?${qs.toString()}`, { method: "DELETE" });
}

export async function fetchSystemLogsPath(): Promise<{ path: string }> {
  const res = await requestJson<{ path: string }>("/api/system/logs");
  return { path: str(res?.path) };
}

type WailsWindow = Window & {
  go?: {
    desktop?: {
      App?: {
        OpenSystemLogs?: () => Promise<void> | void;
      };
    };
  };
};

export function isDesktopRuntime(): boolean {
  return typeof window !== "undefined" && Boolean((window as WailsWindow).go);
}

export async function openSystemLogs(): Promise<string> {
  const app = (window as WailsWindow).go?.desktop?.App;
  if (app?.OpenSystemLogs) {
    await Promise.resolve(app.OpenSystemLogs());
    return "";
  }
  const res = await fetchSystemLogsPath();
  return res.path;
}

export function defaultPeriods(): PeriodStats[] {
  return TIME_WINDOWS.map((label) => ({
    label,
    input_tokens: 0,
    cached_tokens: 0,
    cache_creation_tokens: 0,
    output_tokens: 0,
    timed_output_tokens: 0,
    duration_ms: 0,
    timed_events: 0,
    cost: 0,
    cache_hit_rate: 0,
  }));
}

const normalizeManifest = (raw: unknown): PluginManifest => {
  const m = record(raw);
  return {
    schema_version: num(m.schema_version),
    id: str(m.id),
    name: str(m.name, str(m.id)),
    source: str(m.source, str(m.name)),
    label: str(m.label),
    version: str(m.version),
    min_app_version: str(m.min_app_version),
    description: str(m.description),
    author: str(m.author),
    homepage: str(m.homepage),
  };
};

const normalizeIndexEntry = (raw: unknown): PluginIndexEntry => {
  const e = record(raw);
  return {
    id: str(e.id),
    name: str(e.name, str(e.id)),
    version: str(e.version),
    description: str(e.description),
    min_app_version: str(e.min_app_version),
    download_url: str(e.download_url),
    sha256: str(e.sha256),
  };
};

export async function fetchSources(): Promise<SourceDescriptor[]> {
  const res = await requestJson<unknown>("/api/sources");
  if (!Array.isArray(res)) return [];
  return res.map((raw) => {
    const d = record(raw);
    return {
      id: str(d.id),
      source: str(d.source),
      label: str(d.label, str(d.source)),
      description: str(d.description),
      version: str(d.version),
      builtin: Boolean(d.builtin),
    };
  });
}

export async function fetchPlugins(): Promise<InstalledPlugin[]> {
  const res = await requestJson<unknown>("/api/plugins");
  if (!Array.isArray(res)) return [];
  return res.map((raw) => {
    const p = record(raw);
    return {
      manifest: normalizeManifest(p.manifest),
      path: str(p.path),
      enabled: Boolean(p.enabled),
    };
  });
}

export async function installPluginZip(file: File): Promise<PluginManifest> {
  const form = new FormData();
  form.append("file", file);
  const res = await fetch("/api/plugins/install", { method: "POST", body: form });
  if (!res.ok) {
    const body = await res.text().catch(() => "");
    throw new Error(`HTTP ${res.status}${body ? `: ${body}` : ""}`);
  }
  return normalizeManifest(await res.json());
}

export async function installPluginURL(url: string, sha256 = ""): Promise<PluginManifest> {
  const res = await requestJson<unknown>("/api/plugins/install", {
    method: "POST",
    body: JSON.stringify({ url, sha256 }),
  });
  return normalizeManifest(res);
}

export async function fetchPluginIndex(): Promise<PluginIndexEntry[]> {
  const res = await requestJson<unknown>("/api/plugins/index");
  const rows = Array.isArray(res)
    ? res
    : Array.isArray(record(res).plugins)
      ? (record(res).plugins as unknown[])
      : [];
  return rows.map(normalizeIndexEntry);
}

export async function removePlugin(id: string): Promise<void> {
  await requestJson<unknown>(`/api/plugins/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export async function setPluginEnabled(id: string, enabled: boolean): Promise<void> {
  await requestJson<unknown>(
    `/api/plugins/${encodeURIComponent(id)}/${enabled ? "enable" : "disable"}`,
    { method: "POST" }
  );
}
