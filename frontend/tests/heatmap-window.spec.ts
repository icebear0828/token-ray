import { expect, test, type Page } from '@playwright/test';

import {
  emptyStatsPayload,
  fulfillEmptyLANScan,
  fulfillJSON,
  fulfillLANStatus,
  periods,
} from './dashboard-helpers';

interface HeatmapDay {
  date: string;
  tokens: number;
  cost: number;
  events: number;
}

function buildHeatmapSeries(
  endDateISO: string,
  days: number,
  pointFn: (index: number, date: string) => { tokens: number; cost: number; events: number }
): HeatmapDay[] {
  const end = new Date(`${endDateISO}T00:00:00Z`);
  return Array.from({ length: days }, (_, idx) => {
    const d = new Date(end);
    d.setUTCDate(end.getUTCDate() - (days - 1 - idx));
    const date = d.toISOString().slice(0, 10);
    const pt = pointFn(idx, date);
    return { date, ...pt };
  });
}

function buildStatsForWindow(
  period: string,
  heatmap: HeatmapDay[],
  granularity: 'hourly' | 'daily' | 'monthly' = 'daily'
) {
  const dailyCosts = heatmap.slice(-Math.min(30, heatmap.length)).map((pt) => ({
    date: pt.date,
    cost: pt.cost,
    tokens: pt.tokens,
  }));

  const totalCost = Number(heatmap.reduce((acc, pt) => acc + pt.cost, 0).toFixed(2));
  const totalTokens = heatmap.reduce((acc, pt) => acc + pt.tokens, 0);
  const totalEvents = heatmap.reduce((acc, pt) => acc + pt.events, 0);

  return {
    ...emptyStatsPayload,
    periods: periods.map((p) => ({
      ...p,
      input_tokens: p.label === period ? Math.round(totalTokens * 0.85) : 100_000,
      cached_tokens: p.label === period ? Math.round(totalTokens * 0.5) : 50_000,
      cache_creation_tokens: 0,
      output_tokens: p.label === period ? Math.round(totalTokens * 0.15) : 15_000,
      cost: p.label === period ? totalCost : 12.5,
      cache_hit_rate: 58.8,
    })),
    charts: {
      granularity,
      daily_costs: dailyCosts,
      calendar_heatmap: heatmap,
      tool_share: [
        { source: 'Antigravity', tokens: totalTokens, total_cost: totalCost, events: totalEvents },
      ],
    },
    sources: [],
    projects: [],
  };
}

async function mockWindowRoutes(
  page: Page,
  payloadByPeriod: Record<string, ReturnType<typeof buildStatsForWindow>>
) {
  await page.route('**/api/stats?*', async (route) => {
    const url = new URL(route.request().url());
    const period = url.searchParams.get('period') ?? '30d';
    const payload = payloadByPeriod[period] ?? payloadByPeriod['30d'];
    await fulfillJSON(route, payload);
  });
  await page.route('**/api/sources', async (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', (route) => fulfillLANStatus(route));
  await page.route('**/api/system/update/check', async (route) =>
    fulfillJSON(route, { current_version: 'v1.14.3', latest_version: 'v1.14.3', has_update: false })
  );
}

test('switching time window updates heatmap cell count, active days, peak tokens, total events, and window badge', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  // 1h: 1 day, active=1, peak=12.0K, events=3
  const heatmap1h = buildHeatmapSeries('2026-12-07', 1, () => ({
    tokens: 12_000,
    cost: 0.32,
    events: 3,
  }));

  // 24h: 2 days crossing month boundary cleanly, active=2, peak=45.0K, events=14
  const heatmap24h = buildHeatmapSeries('2026-12-01', 2, (idx) =>
    idx === 0
      ? { tokens: 18_000, cost: 0.55, events: 5 }
      : { tokens: 45_000, cost: 1.42, events: 9 }
  );

  // 7d: 7 days, active=5, peak=120.0K, events=40
  const heatmap7d = buildHeatmapSeries('2026-12-07', 7, (idx) =>
    idx === 1 || idx === 4
      ? { tokens: 0, cost: 0, events: 0 }
      : idx === 6
        ? { tokens: 120_000, cost: 3.6, events: 16 }
        : { tokens: 30_000 + idx * 5_000, cost: 0.9, events: 6 }
  );

  // 30d: 30 days, active=20, peak=240.0K, events=120
  const heatmap30d = buildHeatmapSeries('2026-12-07', 30, (idx) => {
    if (idx % 3 === 0) return { tokens: 0, cost: 0, events: 0 };
    if (idx === 29) return { tokens: 240_000, cost: 7.2, events: 25 };
    return { tokens: 40_000 + (idx % 5) * 15_000, cost: 1.2, events: 5 };
  });

  // 3mo: 90 days, active=60, peak=510.0K, events=360
  const heatmap3mo = buildHeatmapSeries('2026-12-07', 90, (idx) => {
    if (idx % 3 === 0) return { tokens: 0, cost: 0, events: 0 };
    if (idx === 89) return { tokens: 510_000, cost: 15.3, events: 65 };
    return { tokens: 50_000 + (idx % 7) * 20_000, cost: 1.5, events: 5 };
  });

  // ALL: 330 days spanning 2026 (2026-01-12 .. 2026-12-07), active=220, peak=1.20M, events=1.3K
  const heatmapAll = buildHeatmapSeries('2026-12-07', 330, (idx) => {
    if (idx % 3 === 0) return { tokens: 0, cost: 0, events: 0 };
    if (idx === 329) return { tokens: 1_200_000, cost: 36.0, events: 205 };
    return { tokens: 80_000 + (idx % 9) * 35_000, cost: 2.1, events: 5 };
  });

  await mockWindowRoutes(page, {
    '1h': buildStatsForWindow('1h', heatmap1h, 'hourly'),
    '24h': buildStatsForWindow('24h', heatmap24h, 'hourly'),
    '7d': buildStatsForWindow('7d', heatmap7d, 'daily'),
    '30d': buildStatsForWindow('30d', heatmap30d, 'daily'),
    '3mo': buildStatsForWindow('3mo', heatmap3mo, 'daily'),
    ALL: buildStatsForWindow('ALL', heatmapAll, 'monthly'),
  });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto('/');

  const section = page.getByTestId('activity-heatmap');
  const badge = page.getByTestId('heatmap-window-badge');
  const cells = page.getByTestId('heatmap-cell');
  const monthLabels = page.getByTestId('heatmap-month-label');

  // Initial default: 30d
  await expect(badge).toHaveText('30D');
  await expect(cells).toHaveCount(30);
  await expect(section).toContainText('20 天');
  await expect(section).toContainText('240.0K');
  await expect(section).toContainText('120');
  expect(await monthLabels.count()).toBeGreaterThanOrEqual(1);

  // Switch to 7d (short window: 7 cells, month label present, crisp hover readout)
  await page.getByRole('tab', { name: '7d', exact: true }).click();
  await expect(badge).toHaveText('7D');
  await expect(cells).toHaveCount(7);
  await expect(section).toContainText('5 天');
  await expect(section).toContainText('120.0K');
  await expect(section).toContainText('40');
  expect(await monthLabels.count()).toBeGreaterThanOrEqual(1);

  // Hover latest cell in 7d -> readout updates
  await cells.last().hover();
  await expect(section).toContainText('2026-12-07');
  await expect(section).toContainText('$3.60');
  await expect(section).toContainText('16 次会话');

  // Switch to 24h (2 days crossing Nov -> Dec)
  await page.getByRole('tab', { name: '24h', exact: true }).click();
  await expect(badge).toHaveText('24H');
  await expect(cells).toHaveCount(2);
  await expect(section).toContainText('2 天');
  await expect(section).toContainText('45.0K');
  await expect(section).toContainText('14');
  await expect(monthLabels).toHaveCount(2);

  // Switch to 1h (1 day)
  await page.getByRole('tab', { name: '1h', exact: true }).click();
  await expect(badge).toHaveText('1H');
  await expect(cells).toHaveCount(1);
  await expect(section).toContainText('1 天');
  await expect(section).toContainText('12.0K');
  await expect(monthLabels).toHaveCount(1);

  // Switch to 3mo (90 cells)
  await page.getByRole('tab', { name: '3mo', exact: true }).click();
  await expect(badge).toHaveText('3MO');
  await expect(cells).toHaveCount(90);
  await expect(section).toContainText('60 天');
  await expect(section).toContainText('510.0K');
  await expect(section).toContainText('360');
  expect(await monthLabels.count()).toBeGreaterThanOrEqual(3);

  // Switch to ALL (330 cells spanning 2026)
  await page.getByRole('tab', { name: 'ALL', exact: true }).click();
  await expect(badge).toHaveText('ALL');
  await expect(cells).toHaveCount(330);
  await expect(section).toContainText('220 天');
  await expect(section).toContainText('1.20M');
  await expect(section).toContainText('1.3K');
  expect(await monthLabels.count()).toBeGreaterThanOrEqual(10);

  // Verify ALL month labels do not overlap horizontally
  const allBoxes = await monthLabels.evaluateAll((els) =>
    els.map((el) => {
      const rect = el.getBoundingClientRect();
      return { text: el.textContent?.trim() ?? '', left: rect.left, right: rect.right };
    })
  );
  for (let i = 1; i < allBoxes.length; i += 1) {
    expect(
      allBoxes[i].left,
      `label "${allBoxes[i].text}" overlaps "${allBoxes[i - 1].text}"`
    ).toBeGreaterThanOrEqual(allBoxes[i - 1].right - 0.5);
  }

  expect(pageErrors).toEqual([]);
});

test('wide multi-year heatmap shows year markers, prevents month overlap, and auto-scrolls to most recent dates', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  const heatmap30d = buildHeatmapSeries('2026-12-07', 30, (idx) => ({
    tokens: 30_000 + idx * 2_000,
    cost: 0.85,
    events: 4,
  }));

  // 520 days spanning 2025-07-06 .. 2026-12-07 (~75 weeks -> overflows desktop container)
  const heatmapMultiYear = buildHeatmapSeries('2026-12-07', 520, (idx) => ({
    tokens: idx % 4 === 0 ? 0 : 60_000 + (idx % 11) * 40_000,
    cost: idx % 4 === 0 ? 0 : 1.9,
    events: idx % 4 === 0 ? 0 : 6,
  }));

  await mockWindowRoutes(page, {
    '30d': buildStatsForWindow('30d', heatmap30d, 'daily'),
    ALL: buildStatsForWindow('ALL', heatmapMultiYear, 'monthly'),
  });

  await page.setViewportSize({ width: 1024, height: 900 });
  await page.goto('/');

  await page.getByRole('tab', { name: 'ALL', exact: true }).click();
  await expect(page.getByTestId('heatmap-window-badge')).toHaveText('ALL');
  await expect(page.getByTestId('heatmap-cell')).toHaveCount(520);

  // Scroll container overflows horizontally and auto-scrolls right so latest dates are visible
  const scrollContainer = page.getByTestId('heatmap-scroll-container');
  const scrollMetrics = await scrollContainer.evaluate((el) => ({
    scrollWidth: el.scrollWidth,
    clientWidth: el.clientWidth,
    scrollLeft: el.scrollLeft,
  }));
  expect(scrollMetrics.scrollWidth).toBeGreaterThan(scrollMetrics.clientWidth);
  expect(scrollMetrics.scrollLeft).toBeGreaterThan(0);
  expect(
    Math.abs(scrollMetrics.scrollLeft - (scrollMetrics.scrollWidth - scrollMetrics.clientWidth))
  ).toBeLessThanOrEqual(4);

  // User can scroll back to older months on the left
  await scrollContainer.evaluate((el) => {
    el.scrollLeft = 0;
  });
  expect(await scrollContainer.evaluate((el) => el.scrollLeft)).toBe(0);

  // Multi-year month header labels show year on new year (ZH: 26年1月) with zero overlap
  const monthLabels = page.getByTestId('heatmap-month-label');
  const zhTexts = await monthLabels.allTextContents();
  expect(zhTexts.some((txt) => txt.includes('26年1月'))).toBe(true);

  const zhBoxes = await monthLabels.evaluateAll((els) =>
    els.map((el) => {
      const rect = el.getBoundingClientRect();
      return { text: el.textContent?.trim() ?? '', left: rect.left, right: rect.right };
    })
  );
  for (let i = 1; i < zhBoxes.length; i += 1) {
    expect(
      zhBoxes[i].left,
      `ZH label "${zhBoxes[i].text}" overlaps "${zhBoxes[i - 1].text}"`
    ).toBeGreaterThanOrEqual(zhBoxes[i - 1].right - 0.5);
  }

  // Switch to EN -> shows Jan '26 with zero overlap
  await page.getByRole('button', { name: 'EN', exact: true }).click();
  const enTexts = await monthLabels.allTextContents();
  expect(enTexts.some((txt) => txt.includes("Jan '26"))).toBe(true);

  const enBoxes = await monthLabels.evaluateAll((els) =>
    els.map((el) => {
      const rect = el.getBoundingClientRect();
      return { text: el.textContent?.trim() ?? '', left: rect.left, right: rect.right };
    })
  );
  for (let i = 1; i < enBoxes.length; i += 1) {
    expect(
      enBoxes[i].left,
      `EN label "${enBoxes[i].text}" overlaps "${enBoxes[i - 1].text}"`
    ).toBeGreaterThanOrEqual(enBoxes[i - 1].right - 0.5);
  }

  // Page itself must not horizontally overflow (scrolling stays contained in heatmap wrapper)
  const docOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > window.innerWidth
  );
  expect(docOverflow).toBe(false);

  // Dark theme renders cleanly with zero overflow
  await page.getByTestId('theme-toggle').click();
  await expect(page.locator('html')).toHaveClass(/\bdark\b/);
  const darkOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > window.innerWidth
  );
  expect(darkOverflow).toBe(false);

  expect(pageErrors).toEqual([]);
});
