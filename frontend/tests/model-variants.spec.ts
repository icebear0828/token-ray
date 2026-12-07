import { expect, test, type Page } from '@playwright/test';

import {
  emptyStatsPayload,
  fulfillEmptyLANScan,
  fulfillJSON,
  fulfillLANStatus,
  periods,
} from './dashboard-helpers';

interface VariantPayloadOptions {
  flashVariantEvents?: number;
  flashVariantCost?: number;
  includeNeonAlphaVariant?: boolean;
  includeDefensiveNoiseVariants?: boolean;
}

function buildVariantPayload(overrides?: VariantPayloadOptions) {
  const flashEvents = overrides?.flashVariantEvents ?? 42;
  const flashCost = overrides?.flashVariantCost ?? 0.48;
  const includeNeonAlpha = overrides?.includeNeonAlphaVariant ?? false;
  const includeDefensiveNoise = overrides?.includeDefensiveNoiseVariants ?? false;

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

  const totalAntigravityCost = Number((flashCost + 0.16 + 4.2 + 0.28 + 1.85).toFixed(4));

  const neonModel = {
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
    ...(includeNeonAlpha
      ? {
          variants: [
            {
              raw_model: 'gemini-4-neon-a',
              model_enum: 'MODEL_PLACEHOLDER_M540',
              events: 14,
              input_tokens: 180_000,
              cached_tokens: 120_000,
              cache_creation_tokens: 0,
              output_tokens: 10_200,
              cost_usd: 1.4,
              last_seen: '2026-12-06T19:30:00Z',
            },
            {
              raw_model: 'gemini-4-neon',
              model_enum: '',
              events: 29,
              input_tokens: 380_000,
              cached_tokens: 280_000,
              cache_creation_tokens: 0,
              output_tokens: 22_500,
              cost_usd: 2.8,
              last_seen: '2026-12-06T18:10:00Z',
            },
          ],
        }
      : {}),
  };

  const antigravityModels = [
    neonModel,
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
          model_enum: '',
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
      model: 'gemini-4-hydrogen',
      events: 21,
      input_tokens: 95_000,
      cached_tokens: 45_000,
      cache_creation_tokens: 0,
      output_tokens: 6_500,
      timed_output_tokens: 0,
      duration_ms: 0,
      timed_events: 0,
      total_cost: 0.28,
      cache_hit_rate: 47.4,
      input_price_per_m: 0.3,
      cached_price_per_m: 0.03,
      cache_creation_price_per_m: 0.3,
      output_price_per_m: 2.5,
      variants: [
        {
          raw_model: 'gemini-flash-worker-agy',
          model_enum: 'MODEL_PLACEHOLDER_M669',
          events: 15,
          input_tokens: 70_000,
          cached_tokens: 35_000,
          cache_creation_tokens: 0,
          output_tokens: 4_800,
          cost_usd: 0.2,
          last_seen: '2026-12-06T14:00:00Z',
        },
        {
          raw_model: 'gemini-4-hydrogen',
          model_enum: '',
          events: 6,
          input_tokens: 25_000,
          cached_tokens: 10_000,
          cache_creation_tokens: 0,
          output_tokens: 1_700,
          cost_usd: 0.08,
          last_seen: '2026-12-05T09:15:00Z',
        },
      ],
    },
    {
      model: 'claude-opus-5-5',
      events: 12,
      input_tokens: 110_000,
      cached_tokens: 70_000,
      cache_creation_tokens: 5_000,
      output_tokens: 9_000,
      timed_output_tokens: 8_000,
      duration_ms: 120_000,
      timed_events: 8,
      total_cost: 1.85,
      cache_hit_rate: 63.6,
      input_price_per_m: 5,
      cached_price_per_m: 0.5,
      cache_creation_price_per_m: 6.25,
      output_price_per_m: 25,
      ...(includeDefensiveNoise
        ? {
            variants: [
              {
                raw_model: 'claude-opus-5-5-high',
                model_enum: 'MODEL_PLACEHOLDER_M402',
                events: 10,
                input_tokens: 95_000,
                cached_tokens: 60_000,
                cache_creation_tokens: 5_000,
                output_tokens: 8_000,
                cost_usd: 1.6,
                last_seen: '2026-12-06T12:00:00Z',
              },
              {
                raw_model: '',
                model_enum: 'MODEL_PLACEHOLDER_M403',
                events: 2,
                input_tokens: 15_000,
                cached_tokens: 10_000,
                cache_creation_tokens: 0,
                output_tokens: 1_000,
                cost_usd: 0.25,
                last_seen: '2026-12-05T10:00:00Z',
              },
            ],
          }
        : {}),
    },
    ...(includeDefensiveNoise
      ? [
          {
            model: 'gemini-4-carbon',
            events: 9,
            input_tokens: 60_000,
            cached_tokens: 30_000,
            cache_creation_tokens: 0,
            output_tokens: 4_000,
            timed_output_tokens: 0,
            duration_ms: 0,
            timed_events: 0,
            total_cost: 0.45,
            cache_hit_rate: 50,
            input_price_per_m: 2,
            cached_price_per_m: 0.2,
            cache_creation_price_per_m: 2,
            output_price_per_m: 10,
            variants: [
              {
                raw_model: 'gemini-4-carbon',
                model_enum: 'MODEL_PLACEHOLDER_M427',
                events: 6,
                input_tokens: 40_000,
                cached_tokens: 20_000,
                cache_creation_tokens: 0,
                output_tokens: 2_500,
                cost_usd: 0.3,
                last_seen: '2026-12-06T11:00:00Z',
              },
              {
                raw_model: 'gemini-4-carbon',
                model_enum: 'MODEL_PLACEHOLDER_M437',
                events: 3,
                input_tokens: 20_000,
                cached_tokens: 10_000,
                cache_creation_tokens: 0,
                output_tokens: 1_500,
                cost_usd: 0.15,
                last_seen: '2026-12-05T11:00:00Z',
              },
            ],
          },
        ]
      : []),
  ];

  return {
    ...emptyStatsPayload,
    periods: periods.map((p) => ({
      ...p,
      input_tokens: 1_325_000,
      cached_tokens: 865_000,
      cache_creation_tokens: 30_000,
      output_tokens: 86_200,
      timed_output_tokens: 66_000,
      duration_ms: 940_000,
      timed_events: 56,
      cost: Number((totalAntigravityCost + 6.42).toFixed(2)),
      cache_hit_rate: 65.3,
    })),
    charts: {
      granularity: 'daily' as const,
      daily_costs: dailyCosts,
      calendar_heatmap: heatmap,
      tool_share: [
        { source: 'Antigravity', tokens: 1_069_200, total_cost: totalAntigravityCost, events: 136 },
        { source: 'Claude Code', tokens: 342_000, total_cost: 6.42, events: 36 },
      ],
    },
    sources: [
      {
        name: 'Antigravity',
        total_input: 1_005_000,
        total_cached: 665_000,
        total_cache_creation: 5_000,
        total_output: 64_200,
        timed_output_tokens: 48_000,
        duration_ms: 640_000,
        timed_events: 42,
        total_cost: totalAntigravityCost,
        total_events: flashEvents + 18 + 43 + 21 + 12,
        cache_hit_rate: 66.2,
        models: antigravityModels,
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
        events: 172,
        input_tokens: 1_325_000,
        cached_tokens: 865_000,
        cache_creation_tokens: 30_000,
        output_tokens: 86_200,
        timed_output_tokens: 66_000,
        duration_ms: 940_000,
        timed_events: 56,
        total_cost: Number((totalAntigravityCost + 6.42).toFixed(2)),
        cache_hit_rate: 65.3,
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

test('plain/effort-only models have no variant badge while genuine variants expand and collapse cleanly', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await mockBaseRoutes(
    page,
    buildVariantPayload({ includeDefensiveNoiseVariants: true })
  );
  await page.goto('/');

  const neonRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-neon"]');
  const flashRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]');
  const hydrogenRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-hydrogen"]');
  const opusRow = page.locator('tr[data-testid="model-attribution-row"][data-model="claude-opus-5-5"]');
  const carbonRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-carbon"]');
  const claudeRow = page.locator('tr[data-testid="model-attribution-row"][data-model="claude-sonnet-4-6"]');

  await expect(neonRow).toBeVisible();
  await expect(flashRow).toBeVisible();
  await expect(hydrogenRow).toBeVisible();
  await expect(opusRow).toBeVisible();
  await expect(carbonRow).toBeVisible();
  await expect(claudeRow).toBeVisible();

  // Plain models without variants (and defensive effort/enum-only payloads) render NO variant badge
  await expect(neonRow.getByTestId('model-variant-toggle')).toHaveCount(0);
  await expect(claudeRow.getByTestId('model-variant-toggle')).toHaveCount(0);
  await expect(opusRow.getByTestId('model-variant-toggle')).toHaveCount(0);
  await expect(carbonRow.getByTestId('model-variant-toggle')).toHaveCount(0);

  // Clicking plain model row does not expand any variant sub-rows
  await neonRow.click();
  await expect(page.getByTestId('model-variant-row')).toHaveCount(0);

  // Genuine suffix preview badge on gemini-3.8-flash (-n + 2 变体), no Mxxx enum promoted
  const flashToggle = flashRow.getByTestId('model-variant-toggle');
  await expect(flashToggle).toBeVisible();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(flashToggle).toContainText('-n');
  await expect(flashToggle).toContainText('2 变体');
  await expect(flashToggle).not.toContainText(/M\d+/);

  // Genuine alias preview badge on gemini-4-hydrogen (gemini-flash-worker-agy + 2 变体), no M669 promoted
  const hydrogenToggle = hydrogenRow.getByTestId('model-variant-toggle');
  await expect(hydrogenToggle).toBeVisible();
  await expect(hydrogenToggle).toContainText('gemini-flash-worker-agy');
  await expect(hydrogenToggle).toContainText('2 变体');
  await expect(hydrogenToggle).not.toContainText('M669');

  // Click toggle button on gemini-3.8-flash -> expands 2 sub-rows
  await flashToggle.click();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'true');

  const flashVariants = page.locator(
    'tr[data-testid="model-variant-row"][data-parent-model="gemini-3.8-flash"]'
  );
  await expect(flashVariants).toHaveCount(2);

  // First sub-row has empty model_enum -> enum tag omitted cleanly
  const firstFlashVariant = flashVariants.nth(0);
  await expect(firstFlashVariant.getByTestId('model-variant-raw')).toHaveText('gemini-3.8-flash-n');
  await expect(firstFlashVariant.getByTestId('model-variant-enum')).toHaveCount(0);
  await expect(firstFlashVariant).toContainText('42');
  await expect(firstFlashVariant).toContainText('60.0K');
  await expect(firstFlashVariant).toContainText('120.0K');
  await expect(firstFlashVariant).toContainText('12.0K');
  await expect(firstFlashVariant).toContainText('$0.48');
  await expect(firstFlashVariant.getByTestId('model-variant-last-seen')).toHaveAttribute(
    'title',
    '2026-12-06T18:30:00Z'
  );

  // Second sub-row has single model_enum -> muted enum tag shown inside sub-row
  const secondFlashVariant = flashVariants.nth(1);
  await expect(secondFlashVariant.getByTestId('model-variant-raw')).toHaveText('gemini-3.8-flash');
  await expect(secondFlashVariant.getByTestId('model-variant-enum')).toHaveText('M318');
  await expect(secondFlashVariant.getByTestId('model-variant-enum')).toHaveAttribute(
    'title',
    'MODEL_PLACEHOLDER_M318'
  );
  await expect(secondFlashVariant).toContainText('18');
  await expect(secondFlashVariant).toContainText('$0.16');

  // Clicking toggle again collapses sub-rows
  await flashToggle.click();
  await expect(flashToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(flashVariants).toHaveCount(0);

  // Keyboard activation (Enter / Space) on gemini-4-hydrogen
  await hydrogenToggle.focus();
  await page.keyboard.press('Enter');
  await expect(hydrogenToggle).toHaveAttribute('aria-expanded', 'true');
  const hydrogenVariants = page.locator(
    'tr[data-testid="model-variant-row"][data-parent-model="gemini-4-hydrogen"]'
  );
  await expect(hydrogenVariants).toHaveCount(2);
  await expect(hydrogenVariants.nth(0).getByTestId('model-variant-raw')).toHaveText(
    'gemini-flash-worker-agy'
  );
  await expect(hydrogenVariants.nth(0).getByTestId('model-variant-enum')).toHaveText('M669');
  await expect(hydrogenVariants.nth(1).getByTestId('model-variant-raw')).toHaveText(
    'gemini-4-hydrogen'
  );
  await expect(hydrogenVariants.nth(1).getByTestId('model-variant-enum')).toHaveCount(0);

  await page.keyboard.press('Space');
  await expect(hydrogenToggle).toHaveAttribute('aria-expanded', 'false');
  await expect(hydrogenVariants).toHaveCount(0);

  expect(pageErrors).toEqual([]);
});

test('newly observed genuine variant gemini-4-neon-a surfaces -a badge, expands, and matches suffix search', async ({
  page,
}) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (err) => pageErrors.push(err.message));

  await mockBaseRoutes(
    page,
    buildVariantPayload({ includeNeonAlphaVariant: true })
  );
  await page.goto('/');

  const modelRows = page.getByTestId('model-attribution-row');
  await expect(modelRows).toHaveCount(5);

  const neonRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-neon"]');
  const neonToggle = neonRow.getByTestId('model-variant-toggle');

  await expect(neonToggle).toBeVisible();
  await expect(neonToggle).toContainText('-a');
  await expect(neonToggle).toContainText('2 变体');
  await expect(neonToggle).not.toContainText('M540');

  // Click row to expand gemini-4-neon variants
  await neonRow.click();
  await expect(neonToggle).toHaveAttribute('aria-expanded', 'true');
  const neonVariants = page.locator(
    'tr[data-testid="model-variant-row"][data-parent-model="gemini-4-neon"]'
  );
  await expect(neonVariants).toHaveCount(2);
  await expect(neonVariants.nth(0).getByTestId('model-variant-raw')).toHaveText('gemini-4-neon-a');
  await expect(neonVariants.nth(0).getByTestId('model-variant-enum')).toHaveText('M540');
  await expect(neonVariants.nth(1).getByTestId('model-variant-raw')).toHaveText('gemini-4-neon');
  await expect(neonVariants.nth(1).getByTestId('model-variant-enum')).toHaveCount(0);

  // Search by suffix "neon-a" narrows strictly to gemini-4-neon
  const search = page.getByPlaceholder('过滤模型或项目...');
  await search.fill('neon-a');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-4-neon');

  // Search by suffix "flash-n" narrows strictly to gemini-3.8-flash
  await search.fill('flash-n');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-3.8-flash');

  // Search by alias "worker-agy" narrows strictly to gemini-4-hydrogen
  await search.fill('worker-agy');
  await expect(modelRows).toHaveCount(1);
  await expect(modelRows.first()).toHaveAttribute('data-model', 'gemini-4-hydrogen');

  // Clear restores all rows
  await search.fill('');
  await expect(modelRows).toHaveCount(5);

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

  const flashVariants = page.locator(
    'tr[data-testid="model-variant-row"][data-parent-model="gemini-3.8-flash"]'
  );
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

  const neonRow = page.locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-neon"]');
  await expect(neonRow.getByTestId('model-variant-toggle')).toHaveCount(0);

  const flashToggle = page
    .locator('tr[data-testid="model-attribution-row"][data-model="gemini-3.8-flash"]')
    .getByTestId('model-variant-toggle');
  const hydrogenToggle = page
    .locator('tr[data-testid="model-attribution-row"][data-model="gemini-4-hydrogen"]')
    .getByTestId('model-variant-toggle');

  await flashToggle.click();
  await hydrogenToggle.click();

  await expect(page.getByTestId('model-variant-row')).toHaveCount(4);

  // Light theme checks
  await expect(page.locator('html')).not.toHaveClass(/\bdark\b/);
  const lightOverflow = await page.evaluate(
    () => document.documentElement.scrollWidth > window.innerWidth
  );
  expect(lightOverflow).toBe(false);

  // Switch to English and check i18n labels
  await page.getByRole('button', { name: 'EN', exact: true }).click();
  await expect(flashToggle).toContainText('2 variants');
  await expect(hydrogenToggle).toContainText('2 variants');
  await expect(flashToggle).toHaveAttribute(
    'aria-label',
    /Collapse 2 variants for gemini-3\.8-flash/i
  );

  // Switch to Dark theme and verify dark surface + zero overflow
  await page.getByTestId('theme-toggle').click();
  await expect(page.locator('html')).toHaveClass(/\bdark\b/);
  await expect(page.getByTestId('model-variant-row')).toHaveCount(4);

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
