import { expect, test, type Route } from '@playwright/test';

import {
  detailsPayload,
  emptyCharts,
  emptyStatsPayload,
  fulfillEmptyLANScan,
  fulfillJSON,
  fulfillLANStatus,
  fulfillLANSelf,
  periods,
} from './dashboard-helpers';

function buildWindowPayload(dailyCostCount: number, cost30d = 28.45, cost7d = 9.99) {
  const start = new Date('2026-05-01T00:00:00Z');
  const dateAt = (offset: number) => {
    const d = new Date(start);
    d.setUTCDate(start.getUTCDate() + offset);
    return d.toISOString().slice(0, 10);
  };

  const dailyCosts = Array.from({ length: dailyCostCount }, (_, idx) => ({
    date: dateAt(idx),
    cost: Number((1.5 + idx * 0.2).toFixed(2)),
    tokens: 2000 + idx * 100,
  }));

  return {
    ...emptyStatsPayload,
    periods: periods.map((p) => {
      if (p.label === '30d') {
        return { ...p, input_tokens: 100000, cached_tokens: 50000, output_tokens: 10000, cost: cost30d, cache_hit_rate: 50 };
      }
      if (p.label === '7d') {
        return { ...p, input_tokens: 40000, cached_tokens: 20000, output_tokens: 4000, cost: cost7d, cache_hit_rate: 50 };
      }
      return p;
    }),
    charts: {
      granularity: 'daily' as const,
      daily_costs: dailyCosts,
      calendar_heatmap: [],
      tool_share: [],
    },
  };
}

test('background poll does not abort slow foreground request (>5s) and timeout exceeds 8s', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await page.clock.install();

  let summaryCount = 0;
  let abortedCount = 0;
  let heldAllSummary: Route | null = null;
  let heldAllDetails: Route | null = null;

  page.on('requestfailed', (req) => {
    if (req.url().includes('/api/stats')) {
      abortedCount += 1;
    }
  });

  await page.route('**/api/stats?*', async (route) => {
    const url = new URL(route.request().url());
    const period = url.searchParams.get('period') ?? '30d';
    const detail = url.searchParams.get('detail') ?? 'summary';
    if (detail === 'summary') {
      summaryCount += 1;
    }
    if (period === 'ALL') {
      if (detail === 'summary') {
        heldAllSummary = route;
        return;
      }
      if (detail === 'details') {
        heldAllDetails = route;
        return;
      }
    }
    await fulfillJSON(route, buildWindowPayload(14));
  });
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );

  await page.goto('/');
  await expect(page.getByText('$28.45').first()).toBeVisible();
  const initialSummaryCount = summaryCount;

  // Click ALL tab: its requests will be held for 12 virtual seconds (> 5s poll, > old 8s timeout).
  await page.getByRole('tab', { name: 'ALL' }).click();
  await expect.poll(() => heldAllSummary !== null).toBe(true);
  await expect.poll(() => heldAllDetails !== null).toBe(true);
  const countAfterClick = summaryCount;
  expect(countAfterClick).toBe(initialSummaryCount + 1);

  // Advance virtual clock 12s while foreground ALL request is still in flight.
  await page.clock.runFor(12000);

  // Background poll MUST NOT have fired or aborted the in-flight foreground request,
  // and requestJson MUST NOT have timed out at 8s.
  expect(summaryCount).toBe(countAfterClick);
  expect(abortedCount).toBe(0);

  // Fulfill the slow ALL responses after 12s.
  await heldAllSummary!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify(buildWindowPayload(6, 28.45, 9.99)),
  });
  await heldAllDetails!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify(detailsPayload('Codex', 'gpt-5.5', 12.34)),
  });

  await expect(page.getByText('gpt-5.5', { exact: true })).toBeVisible();
  await expect(page.getByText('刷新失败')).toHaveCount(0);

  // 5s AFTER the slow foreground request settled, background polling resumes cleanly.
  await page.clock.runFor(5200);
  await expect.poll(() => summaryCount).toBeGreaterThanOrEqual(countAfterClick + 1);
  expect(pageErrors).toEqual([]);
});

test('summary and details requests fire in parallel and hydrate progressively', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  let heldSummary: Route | null = null;
  let heldDetails: Route | null = null;

  await page.route('**/api/stats?*', async (route) => {
    const url = new URL(route.request().url());
    const detail = url.searchParams.get('detail') ?? 'summary';
    if (detail === 'summary' && !heldSummary) {
      heldSummary = route;
      return;
    }
    if (detail === 'details' && !heldDetails) {
      heldDetails = route;
      return;
    }
    await fulfillJSON(route, emptyStatsPayload);
  });
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );

  await page.goto('/');

  // Both summary AND details MUST be in-flight simultaneously before summary fulfills.
  await expect.poll(() => heldSummary !== null).toBe(true);
  await expect.poll(() => heldDetails !== null).toBe(true);

  // Resolve summary first: KPIs render immediately even while details is still pending.
  await heldSummary!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify(buildWindowPayload(14, 28.45, 9.99)),
  });
  await expect(page.getByText('$28.45').first()).toBeVisible();
  await expect(page.getByText('gpt-5.5', { exact: true })).toHaveCount(0);

  // Resolve details next: model & project tables hydrate.
  await heldDetails!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify(detailsPayload('Codex', 'gpt-5.5', 28.45)),
  });
  await expect(page.getByText('gpt-5.5', { exact: true })).toBeVisible();
  await expect(page.getByText('token', { exact: true })).toBeVisible();
  expect(pageErrors).toEqual([]);
});

test('window tab switch keeps DailyCostChart rendered without skeleton flash', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  let held7dSummary: Route | null = null;
  let held7dDetails: Route | null = null;

  await page.route('**/api/stats?*', async (route) => {
    const url = new URL(route.request().url());
    const period = url.searchParams.get('period') ?? '30d';
    const detail = url.searchParams.get('detail') ?? 'summary';
    if (period === '7d') {
      if (detail === 'summary') {
        held7dSummary = route;
        return;
      }
      if (detail === 'details') {
        held7dDetails = route;
        return;
      }
    }
    await fulfillJSON(route, buildWindowPayload(14, 28.45, 9.99));
  });
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );

  await page.goto('/');
  await expect(page.getByTestId('daily-cost-bar')).toHaveCount(14);
  await expect(page.getByText('$28.45').first()).toBeVisible();

  await page.getByRole('tab', { name: '7d' }).click();
  await expect.poll(() => held7dSummary !== null).toBe(true);

  // KPI immediately updates from existing data.periods, and chart enters subtle refreshing state
  // while keeping bars mounted (no skeleton blank).
  await expect(page.getByText('$9.99').first()).toBeVisible();
  await expect(page.getByTestId('daily-cost-chart')).toHaveAttribute('data-refreshing', 'true');
  await expect(page.getByTestId('daily-cost-bar')).toHaveCount(14);

  await held7dSummary!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify(buildWindowPayload(7, 28.45, 9.99)),
  });
  await held7dDetails?.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ ...emptyStatsPayload, charts: emptyCharts }),
  });

  await expect(page.getByTestId('daily-cost-chart')).toHaveAttribute('data-refreshing', 'false');
  await expect(page.getByTestId('daily-cost-bar')).toHaveCount(7);
  expect(pageErrors).toEqual([]);
});

test('PricingDrawer lazily renders 585 models in chunks of 30, supports search, keeps new models on top, and saves all entries', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  const pricingData = Array.from({ length: 585 }, (_, idx) => ({
    model: `model-${String(idx + 1).padStart(3, '0')}`,
    input_price_per_m: 1.5,
    cached_price_per_m: 0.15,
    cache_creation_price_per_m: 1.875,
    output_price_per_m: 6,
  }));

  let savedPayload: Array<{ model: string; input_price_per_m: number }> | null = null;

  await page.route('**/api/stats?*', (route) => fulfillJSON(route, emptyStatsPayload));
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );
  await page.route('**/api/pricing', async (route) => {
    if (route.request().method() === 'PUT') {
      savedPayload = (await route.request().postDataJSON()) as Array<{
        model: string;
        input_price_per_m: number;
      }>;
      await fulfillJSON(route, { ok: true });
      return;
    }
    await fulfillJSON(route, pricingData);
  });

  await page.goto('/');
  await page.getByRole('button', { name: '模型单价' }).click();

  const cards = page.getByTestId('pricing-model-card');
  await expect(cards).toHaveCount(30);

  // Load next chunk via Show More button
  const loadMoreBtn = page.getByTestId('pricing-load-more');
  await expect(loadMoreBtn).toBeVisible();
  await loadMoreBtn.click();
  await expect(cards).toHaveCount(60);

  // Filter using search input
  const searchInput = page.getByTestId('pricing-search-input');
  await searchInput.fill('model-580');
  await expect(cards).toHaveCount(1);
  await expect(cards.first()).toContainText('model-580');

  // Edit input price on the filtered model
  const inputPriceField = page.locator('#pricing-model-580-input_price_per_m');
  await inputPriceField.fill('42.5');

  // Clear search and add a model that sorts alphabetically last; it must stay pinned at top
  await searchInput.fill('');
  await expect(cards).toHaveCount(30);

  await page.locator('#pricing-add-model-input').fill('zzz-custom-model');
  await page.getByRole('button', { name: '添加', exact: true }).click();
  await expect(cards.first()).toContainText('zzz-custom-model');

  // Save must persist the FULL 586 entries (not just visible/filtered) with updated price
  await page.getByRole('button', { name: '保存单价配置' }).click();
  await expect.poll(() => savedPayload !== null).toBe(true);
  expect(savedPayload!.length).toBe(586);
  const edited = savedPayload!.find((entry) => entry.model === 'model-580');
  expect(edited?.input_price_per_m).toBe(42.5);
  expect(savedPayload!.some((entry) => entry.model === 'zzz-custom-model')).toBe(true);
  expect(pageErrors).toEqual([]);
});

test('DevicesDrawer shows loading skeleton while fetching instead of flashing empty state', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  let heldDevices: Route | null = null;

  await page.route('**/api/stats?*', (route) => fulfillJSON(route, emptyStatsPayload));
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/lan/self', (route) => fulfillLANSelf(route, 'local-box'));
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );
  await page.route('**/api/devices**', async (route) => {
    heldDevices = route;
  });

  await page.goto('/');
  await page.getByRole('button', { name: '设备管理' }).click();

  await expect.poll(() => heldDevices !== null).toBe(true);
  await expect(page.getByTestId('devices-loading-skeleton')).toBeVisible();
  await expect(page.getByText('暂无设备记录')).toHaveCount(0);

  await heldDevices!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify([
      {
        id: 'local-box',
        display_name: 'Workstation',
        events: 42,
        input_tokens: 5000,
        cached_tokens: 1000,
        cache_creation_tokens: 0,
        output_tokens: 500,
        total_cost: 1.25,
        first_seen: '2026-05-01T00:00:00Z',
        last_seen: '2026-05-10T00:00:00Z',
      },
    ]),
  });

  await expect(page.getByTestId('devices-loading-skeleton')).toHaveCount(0);
  await expect(page.getByTestId('device-row')).toHaveCount(1);
  await expect(page.getByText('Workstation', { exact: true })).toBeVisible();

  // Reopen with empty device list: empty state appears ONLY after loading finishes.
  await page.keyboard.press('Escape');
  await expect(page.getByRole('dialog')).toHaveCount(0);

  let heldEmptyDevices: Route | null = null;
  await page.unroute('**/api/devices**');
  await page.route('**/api/devices**', async (route) => {
    heldEmptyDevices = route;
  });

  await page.getByRole('button', { name: '设备管理' }).click();
  await expect.poll(() => heldEmptyDevices !== null).toBe(true);
  await expect(page.getByTestId('devices-loading-skeleton')).toBeVisible();
  await expect(page.getByText('暂无设备记录')).toHaveCount(0);

  await heldEmptyDevices!.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify([]),
  });
  await expect(page.getByTestId('devices-loading-skeleton')).toHaveCount(0);
  await expect(page.getByText('暂无设备记录')).toBeVisible();
  expect(pageErrors).toEqual([]);
});

test('AttributionTables paginates large project lists in +50 chunks instead of dumping all rows at once', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  const manyProjects = Array.from({ length: 150 }, (_, idx) => ({
    project: `workspace-${String(idx + 1).padStart(3, '0')}`,
    events: 100 - (idx % 50),
    input_tokens: 10000,
    cached_tokens: 5000,
    cache_creation_tokens: 0,
    output_tokens: 500,
    timed_output_tokens: 0,
    duration_ms: 0,
    timed_events: 0,
    total_cost: Number((200 - idx).toFixed(2)),
    cache_hit_rate: 50,
  }));

  await page.route('**/api/stats?*', (route) =>
    fulfillJSON(route, { ...emptyStatsPayload, projects: manyProjects })
  );
  await page.route('**/api/sources', (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', fulfillLANStatus);
  await page.route('**/api/system/update/check', (route) =>
    fulfillJSON(route, { current_version: 'v1.14.2', latest_version: 'v1.14.2', has_update: false })
  );

  await page.goto('/');

  const projectRows = page.getByTestId('project-attribution-row');
  await expect(projectRows).toHaveCount(25);

  const loadMoreProjectsBtn = page.getByTestId('projects-load-more');
  await expect(loadMoreProjectsBtn).toBeVisible();
  await loadMoreProjectsBtn.click();
  await expect(projectRows).toHaveCount(75);

  await loadMoreProjectsBtn.click();
  await expect(projectRows).toHaveCount(125);

  // Remaining 25 <= 50, clicking reveals all 150
  await loadMoreProjectsBtn.click();
  await expect(projectRows).toHaveCount(150);

  // Show less collapses back to 25
  await page.getByRole('button', { name: '收起至前 25 项' }).click();
  await expect(projectRows).toHaveCount(25);

  expect(pageErrors).toEqual([]);
});
