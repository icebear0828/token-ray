import { expect, test, type Page } from '@playwright/test';

import {
  emptyStatsPayload,
  fulfillEmptyLANScan,
  fulfillJSON,
  fulfillLANStatus,
  periods,
} from './dashboard-helpers';

function buildVariantPayload(overrides?: { flashVariantEvents?: number; flashVariantCost?: number }) {
  const flashEvents = overrides?.flashVariantEvents ?? 42;
  const flashCost = overrides?.flashVariantCost ?? 0.48;

  const start = new Date('2026-11-23T00:00:00Z');
  const dateAt = (offset: number) => {
    const d = new Date(start);
    d.setUTCDate(start.getUTCDate() + offset);
    return d.toISOString().slice(0, 10);
  };

  const dailyCosts = Array.from({ length: 14 }, (_, idx) => ({
    date: dateAt(idx),
    cost: Number((1.1 + idx * 0.35).toFixed(2)),
    tokens: 18000 + idx * 6500,
  }));

  const heatmap = dailyCosts.map((pt) => ({
    date: pt.date,
    tokens: pt.tokens,
    cost: pt.cost,
    events: Math.max(2, Math.round(pt.tokens / 4000)),
  }));

  const totalAntigravityCost = Number((flashCost + 0.16 + 4.2 + 0.135).toFixed(4));

  return {
    ...emptyStatsPayload,
    periods: periods.map((p) => ({
      ...p,
      input_tokens: 1_173_000,
      cached_tokens: 770_000,
      cache_creation_tokens: 25_000,
      output_tokens: 74_200,
      timed_output_tokens: 58_000,
      duration_ms: 820_000,
      timed_events: 48,
      cost: Number((totalAntigravityCost + 6.42).toFixed(2)),
      cache_hit_rate: 65.6,
    })),
    charts: {
      granularity: 'daily' as const,
      daily_costs: dailyCosts,
      calendar_heatmap: heatmap,
      tool_share: [
        { source: 'Antigravity', tokens: 905_200, total_cost: totalAntigravityCost, events: 114 },
        { source: 'Claude Code', tokens: 342_000, total_cost: 6.42, events: 36 },
      ],
    },
    sources: [
      {
        name: 'Antigravity',
        total_input: 853_000,
        total_cached: 570_000,
        total_cache_creation: 0,
        total_output: 52_200,
        timed_output_tokens: 40_000,
        duration_ms: 520_000,
        timed_events: 34,
        total_cost: totalAntigravityCost,
        total_events: flashEvents + 18 + 43 + 11,
        cache_hit_rate: 66.8,
        models: [
          {
            model: 'gemini-4-neon',
            events: 43,
            input_tokens: 560_000,
            cached_tokens: 400_000,
            cache_creation_tokens: 0,
            output_tokens: 32_700,
            timed_output_tokens: 28_000,
            duration_ms: 350_000,
            timed_events: 22,
            total_cost: 4.2,
            cache_hit_rate: 71.4,
            input_price_per_m: 2.5,
            cached_price_per_m: 0.25,
            cache_creation_price_per_m: 2.5,
            output_price_per_m: 15,
            variants: [
              {
                raw_model: 'gemini-4-neon',
                model_enum: 'MODEL_PLACEHOLDER_M535',
                events: 31,
                input_tokens: 420_000,
                cached_tokens: 310_000,
                cache_creation_tokens: 0,
                output_tokens: 24_500,
                cost_usd: 3.12,
                last_seen: '2026-12-06T19:05:00Z',
              },
              {
                raw_model: 'gemini-4-neon',
                model_enum: 'MODEL_PLACEHOLDER_M532',
                events: 12,
                input_tokens: 140_000,
                cached_tokens: 90_000,
                cache_creation_tokens: 0,
                output_tokens: 8_200,
                cost_usd: 1.08,
                last_seen: '2026-12-05T11:20:00Z',
              },
            ],
          },
          {
            model: 'gemini-3.8-flash',
            events: flashEvents + 18,
            input_tokens: 240_000,
            cached_tokens: 150_000,
            cache_creation_tokens: 0,
            output_tokens: 16_000,
            timed_output_tokens: 12_000,
            duration_ms: 170_000,
            timed_events: 12,
            total_cost: Number((flashCost + 0.16).toFixed(2)),
            cache_hit_rate: 62.5,
            input_price_per_m: 0.5,
            cached_price_per_m: 0.05,
            cache_creation_price_per_m: 0.5,
            output_price_per_m: 3,
            variants: [
              {
                raw_model: 'gemini-3.8-flash-n',
                model_enum: 'MODEL_PLACEHOLDER_M319',
                events: flashEvents,
                input_tokens: 180_000,
                cached_tokens: 120_000,
                cache_creation_tokens: 0,
                output_tokens: 12_000,
                cost_usd: flashCost,
                last_seen: '2026-12-06T18:30:00Z',
              },
              {
                raw_model: 'gemini-3.8-flash',
                model_enum: 'MODEL_PLACEHOLDER_M318',
                events: 18,
                input_tokens: 60_000,
                cached_tokens: 30_000,
                cache_creation_tokens: 0,
                output_tokens: 4_000,
                cost_usd: 0.16,
                last_seen: '2026-12-06T16:10:00Z',
              },
            ],
          },
          {
            model: 'gemini-3.5-flash',
            events: 11,
            input_tokens: 53_000,
            cached_tokens: 20_000,
            cache_creation_tokens: 0,
            output_tokens: 3_500,
            timed_output_tokens: 0,
            duration_ms: 0,
            timed_events: 0,
            total_cost: 0.135,
            cache_hit_rate: 37.7,
            input_price_per_m: 0.3,
            cached_price_per_m: 0.03,
            cache_creation_price_per_m: 0.3,
            output_price_per_m: 2.5,
            variants: [
              {
                raw_model: 'gemini-flash-worker-agy',
                model_enum: 'MODEL_PLACEHOLDER_M401',
                events: 9,
                input_tokens: 45_000,
                cached_tokens: 20_000,
                cache_creation_tokens: 0,
                output_tokens: 3_000,
                cost_usd: 0.12,
                last_seen: '2026-12-06T14:00:00Z',
              },
              {
                raw_model: '',
                model_enum: 'MODEL_PLACEHOLDER_M402',
                events: 2,
                input_tokens: 8_000,
                cached_tokens: 0,
                cache_creation_tokens: 0,
                output_tokens: 500,
                cost_usd: 0.015,
                last_seen: '2026-12-04T09:15:00Z',
              },
            ],
          },
        ],
      },
      {
        name: 'Claude Code',
        total_input: 320_000,
        total_cached: 200_000,
        total_cache_creation: 25_000,
        total_output: 22_000,
        timed_output_tokens: 18_000,
        duration_ms: 300_000,
        timed_events: 14,
        total_cost: 6.42,
        total_events: 36,
        cache_hit_rate: 62.5,
        models: [
          {
            model: 'claude-sonnet-4-6',
            events: 36,
            input_tokens: 320_000,
            cached_tokens: 200_000,
            cache_creation_tokens: 25_000,
            output_tokens: 22_000,
            timed_output_tokens: 18_000,
            duration_ms: 300_000,
            timed_events: 14,
            total_cost: 6.42,
            cache_hit_rate: 62.5,
            input_price_per_m: 3,
            cached_price_per_m: 0.3,
            cache_creation_price_per_m: 3.75,
            output_price_per_m: 15,
          },
        ],
      },
    ],
    projects: [
      {
        project: 'ai-flight-dashboard',
        events: 150,
        input_tokens: 1_173_000,
        cached_tokens: 770_000,
        cache_creation_tokens: 25_000,
        output_tokens: 74_200,
        timed_output_tokens: 58_000,
        duration_ms: 820_000,
        timed_events: 48,
        total_cost: Number((totalAntigravityCost + 6.42).toFixed(2)),
        cache_hit_rate: 65.6,
      },
    ],
  };
}

async function mockBaseRoutes(page: Page, payload: unknown) {
  await page.route('**/api/stats?*', async (route) => {
    await fulfillJSON(route, payload);
  });
  await page.route('**/api/sources', async (route) => {
    await fulfillJSON(route, []);
  });
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', (route) => fulfillLANStatus(route));
  await page.route('**/api/system/update/check', async (route) => {
    await fulfillJSON(route, {
      current_version: 'v1.14.3',
      latest_version: 'v1.14.3',
      has_update: false,
    });
  });
}

test('model rows render variant badges and expand/collapse sub-rows via click and keyboard', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await mockBaseRoutes(page, buildVariantPayload());
  await page.goto('/');

  const flashRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]');
  const neonRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-neon"]');
  const workerRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.5-flash"]');
  const claudeRow = page.locator('tr[data-testid="model-attribution-row"][data-model="claude-sonnet-4-6"]');

  await expect(flashRow).toBeVisible();
  await expect(neonRow).toBeVisible();
  await expect(workerRow).toBeVisible();
  await expect(claudeRow).toBeVisible();

  // Standalone model without variants shows no expand toggle
  await expect(claudeRow.getByTestId('model-variant-toggle')).toHaveCount(0);

  // Suffix preview badge on gemini-3.8-flash (-n + 2 变体)
  const flashToggle = flashRow.getByTestId('model-variant-toggle');
  await expect(flashToggle).toBeVisible();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(flashToggle).toContainText('-n');
  await expect(flashToggle).toContainText('2 变体');

  // Enum preview badge on gemini-4-neon (M535 / M532 + 2 变体)
  const neonToggle = neonRow.getByTestId('model-variant-toggle');
  await expect(neonToggle).toBeVisible();
  await expect(neonToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(neonToggle).toContainText('M535');
  await expect(neonToggle).toContainText('M532');
  await expect(neonToggle).toContainText('2 变体');

  // Distinct raw_model alias preview on gemini-3.5-flash
  const workerToggle = workerRow.getByTestId('model-variant-toggle');
  await expect(workerToggle).toContainText('gemini-flash-worker-agy');
  await expect(workerToggle).toContainText('2 变体');

  // Sub-rows are collapsed initially
  await expect(page.getByTestId('model-variant-row')).toHaveCount(0);

  // Click toggle button on gemini-3.8-flash -> expands 2 sub-rows
  await flashToggle.click();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'true');

  const flashVariants = page.locator('tr[data-testid="model-variant-row"][data-parent-model="gemini-3.8-flash"]');
  await expect(flashVariants).toHaveCount(2);

  const firstVariant = flashVariants.nth(0);
  await expect(firstVariant.getByTestId('model-variant-raw')).toHaveText('gemini-3.8-flash-n');
  await expect(firstVariant.getByTestId('model-variant-enum')).toHaveText('M319');
  await expect(firstVariant.getByTestId('model-variant-enum')).toHaveAttribute('title', 'MODEL_PLACEHOLDER_M319');
  await expect(firstVariant).toContainText('42');
  await expect(firstVariant).toContainText('60.0K');
  await expect(firstVariant).toContainText('120.0K');
  await expect(firstVariant).toContainText('12.0K');
  await expect(firstVariant).toContainText('$0.48');
  await expect(firstVariant.getByTestId('model-variant-last-seen')).toHaveAttribute('title', '2026-12-06T18:30:00Z');

  const secondVariant = flashVariants.nth(1);
  await expect(secondVariant.getByTestId('model-variant-raw')).toHaveText('gemini-3.8-flash');
  await expect(secondVariant.getByTestId('model-variant-enum')).toHaveText('M318');
  await expect(secondVariant.getByTestId('model-variant-enum')).toHaveAttribute('title', 'MODEL_PLACEHOLDER_M318');
  await expect(secondVariant).toContainText('18');
  await expect(secondVariant).toContainText('$0.16');

  // Clicking toggle again collapses sub-rows
  await flashToggle.click();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(flashVariants).toHaveCount(0);

  // Clicking the row itself expands gemini-4-neon
  await neonRow.click();
  await expect(neonToggle).toHaveAttribute('aria-expanded', 'true');
  const neonVariants = page.locator('tr[data-testid="model-variant-row"][data-parent-model="gemini-4-neon"]');
  await expect(neonVariants).toHaveCount(2);
  await expect(neonVariants.nth(0).getByTestId('model-variant-enum')).toHaveText('M535');
  await expect(neonVariants.nth(0).getByTestId('model-variant-enum')).toHaveAttribute('title', 'MODEL_PLACEHOLDER_M535');
  await expect(neonVariants.nth(1).getByTestId('model-variant-enum')).toHaveText('M532');
  await expect(neonVariants.nth(1).getByTestId('model-variant-enum')).toHaveAttribute('title', 'MODEL_PLACEHOLDER_M532');

  // Keyboard activation (Enter / Space) + empty raw_model fallback
  await workerToggle.focus();
  await page.keyboard.press('Enter');
  await expect(workerToggle).toHaveAttribute('aria-expanded', 'true');
  const workerVariants = page.locator('tr[data-testid="model-variant-row"][data-parent-model="gemini-3.5-flash"]');
  await expect(workerVariants).toHaveCount(2);
  await expect(workerVariants.nth(0).getByTestId('model-variant-raw')).toHaveText('gemini-flash-worker-agy');
  await expect(workerVariants.nth(1).getByTestId('model-variant-raw')).toHaveText('(空)');

  await page.keyboard.press('Space');
  await expect(workerToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(workerVariants).toHaveCount(0);

  expect(pageErrors).toEqual([]);
});

test('search filter matches variant raw_model suffix and model_enum', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await mockBaseRoutes(page, buildVariantPayload());
  await page.goto('/');

  const modelRows = page.getByTestId('model-attribution-row');
  await expect(modelRows).toHaveCount(4);

  const search = page.getByPlaceholder('过滤模型或项目...');

  // Search by suffix "-n" finds gemini-3.8-flash via its variant (and gemini-4-neon contains "-n")
  await search.fill('-n');
  await expect(modelRows).toHaveCount(2);
  await expect(
    page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]')
  ).toBeVisible();
  await expect(
    page.locator('tr[data-testid="model-attribution-row"][data-model="claude-sonnet-4-6"]')
  ).toHaveCount(0);

  // Search by unambiguous suffix "flash-n" narrows strictly to gemini-3.8-flash
  await search.fill('flash-n');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-3.8-flash');

  // Search by compact enum "M535" finds gemini-4-neon
  await search.fill('M535');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-4-neon');

  // Search by distinct raw_model alias "worker-agy" finds gemini-3.5-flash
  await search.fill('worker-agy');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-3.5-flash');

  // Search by full placeholder enum "MODEL_PLACEHOLDER_M319" finds gemini-3.8-flash
  await search.fill('MODEL_PLACEHOLDER_M319');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-3.8-flash');

  // Clear restores all rows
  await search.fill('');
  await expect(modelRows).toHaveCount(4);

  expect(pageErrors).toEqual([]);
});

test('expanded variant state persists across 5s background polling refreshes', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await page.clock.install();

  let pollCycle = 0;
  await page.route('**/api/stats?*', async (route) => {
    const url = new URL(route.request().url());
    if ((url.searchParams.get('detail') ?? 'summary') === 'details') {
      pollCycle += 1;
    }
    const payload =
      pollCycle >= 2
        ? buildVariantPayload({ flashVariantEvents: 49, flashVariantCost: 0.59 })
        : buildVariantPayload({ flashVariantEvents: 42, flashVariantCost: 0.48 });
    await fulfillJSON(route, payload);
  });
  await page.route('**/api/sources', async (route) => fulfillJSON(route, []));
  await page.route('**/api/lan/scan', fulfillEmptyLANScan);
  await page.route('**/api/lan/status', (route) => fulfillLANStatus(route));
  await page.route('**/api/system/update/check', async (route) =>
    fulfillJSON(route, { current_version: 'v1.14.3', latest_version: 'v1.14.3', has_update: false })
  );

  await page.goto('/');

  const flashRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]');
  const flashToggle = flashRow.getByTestId('model-variant-toggle');
  await flashToggle.click();

  const flashVariants = page.locator('tr[data-testid="model-variant-row"][data-parent-model="gemini-3.8-flash"]');
  await expect(flashVariants).toHaveCount(2);
  await expect(flashVariants.nth(0)).toContainText('$0.48');
  await expect(flashVariants.nth(0)).toContainText('42');

  // Advance clock past 5s background poll interval
  await page.clock.runFor(5200);
  await expect.poll(() => pollCycle).toBeGreaterThanOrEqual(2);

  // Expanded state must stay open and reflect updated numbers
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'true');
  await expect(flashVariants).toHaveCount(2);
  await expect(flashVariants.nth(0)).toContainText('$0.59');
  await expect(flashVariants.nth(0)).toContainText('49');

  expect(pageErrors).toEqual([]);
});

test('expanded variants render cleanly in Light and Dark themes and both EN/ZH locales', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await page.setViewportSize({ width: 1440, height: 900 });
  await mockBaseRoutes(page, buildVariantPayload());
  await page.goto('/');

  const neonToggle = page
    .locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-neon"]')
    .getByTestId('model-variant-toggle');
  const flashToggle = page
    .locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]')
    .getByTestId('model-variant-toggle');
  const workerToggle = page
    .locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.5-flash"]')
    .getByTestId('model-variant-toggle');

  await neonToggle.click();
  await flashToggle.click();
  await workerToggle.click();

  await expect(page.getByTestId('model-variant-row')).toHaveCount(6);

  // Light theme checks
  await expect(page.locator('html')).not.toHaveClass(/\bdark\b/);
  const lightOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > window.innerWidth
  );
  expect(lightOverflow).toBe(false);

  // Switch to English and check i18n labels
  await page.getByRole('button', { name: 'EN', exact: true }).click();
  await expect(flashToggle).toContainText('2 variants');
  await expect(neonToggle).toContainText('2 variants');
  await expect(flashToggle).toHaveAttribute('aria-label', /Collapse 2 variants for gemini-3\.8-flash/i);
  await expect(
    page
      .locator('tr[data-testid="model-variant-row"][data-parent-model="gemini-3.5-flash"]')
      .nth(1)
      .getByTestId('model-variant-raw')
  ).toHaveText('(empty)');

  // Switch to Dark theme and verify dark surface + zero overflow
  await page.getByTestId('theme-toggle').click();
  await expect(page.locator('html')).toHaveClass(/\bdark\b/);
  await expect(page.getByTestId('model-variant-row')).toHaveCount(6);

  const darkVariantBg = await page
    .getByTestId('model-variant-row')
    .first()
    .evaluate((el) => getComputedStyle(el).backgroundColor);
  expect(darkVariantBg).not.toBe('rgb(255, 255, 255)');

  const darkOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > window.innerWidth
  );
  expect(darkOverflow).toBe(false);

  expect(pageErrors).toEqual([]);
});
