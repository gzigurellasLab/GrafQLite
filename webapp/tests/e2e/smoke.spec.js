import { expect, test } from '@playwright/test';

test.beforeEach(async ({ page }) => {
  await page.goto('/');
  await expect(page.locator('.node-table')).toBeVisible();
  await expect(page.locator('.canvas-wrap')).toHaveCSS('margin-bottom', '0px');
  await expect(page.locator('.canvas-wrap')).toHaveCSS('padding-bottom', '0px');
});

test('keeps the canvas toolbar visible with settings open and explore collapsed', async ({ page }) => {
  await expect(page.getByRole('button', { name: 'Rearrange', exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  await expect(page.locator('.settings-panel')).toBeVisible();
  await expect(page.locator('.node-table')).toBeVisible();
  await page.locator('.settings-panel button[aria-label="Close sidebar"]').click();
  await page.locator('.node-table tbody tr').first().click();
  await expect(page.locator('.graph-node').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Rearrange', exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  await expect(page.locator('.settings-panel')).toBeVisible();
  await expect(page.locator('.table-toolbar')).toBeVisible();
  await page.getByRole('button', { name: 'Explore', exact: true }).click();
  await expect(page.locator('.schema-panel')).toBeVisible();
  await page.locator('.schema-panel button[aria-label="Close sidebar"]').click();
  await expect(page.locator('.table-toolbar')).toBeVisible();
  await expect(page.locator('.table-toolbar button[aria-label="Explore"]')).toBeVisible();
});

test('supports structured search and distinguishes empty results from failures', async ({ page }) => {
  await page.getByRole('button', { name: 'Explore', exact: true }).click();
  await expect(page.locator('.search-form')).toBeVisible();
  const search = page.locator('.search-form input');
  await search.fill('label:Person name:alice');
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await expect(page.locator('.node-table tbody tr')).toHaveCount(1);
  await expect(page.locator('.table-pagination')).toContainText('of 1 nodes');

  await search.fill('name:nobody');
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await expect(page.locator('.table-empty')).toHaveText('No nodes match these search filters.');
  await expect(page.locator('.table-error')).toHaveCount(0);

  await page.route('**/api/explore*', async (route) => {
    await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'temporary search outage' }) });
  });
  await search.fill('name:alice');
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await expect(page.locator('.table-error')).toContainText('Search failed. Try again.');
  await expect(page.locator('.table-empty')).toHaveCount(0);
});

test('opens drawers on demand and resizes them', async ({ page }) => {
  await expect(page.getByRole('button', { name: 'Explore', exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Explore', exact: true }).click();
  const exploreDrawer = page.locator('.schema-panel');
  const exploreWidth = await exploreDrawer.evaluate((element) => element.getBoundingClientRect().width);
  await page.getByRole('separator', { name: 'Resize Explore sidebar' }).focus();
  await page.keyboard.press('ArrowRight');
  await expect.poll(() => exploreDrawer.evaluate((element) => element.getBoundingClientRect().width)).toBe(exploreWidth + 16);

  await page.locator('.schema-panel button[aria-label="Close sidebar"]').click();
  await page.locator('.node-table tbody tr').first().click();
  await page.getByRole('button', { name: 'Settings', exact: true }).click();
  const settingsDrawer = page.locator('.settings-panel');
  const settingsWidth = await settingsDrawer.evaluate((element) => element.getBoundingClientRect().width);
  await page.getByRole('separator', { name: 'Resize inspector' }).focus();
  await page.keyboard.press('ArrowLeft');
  await expect.poll(() => settingsDrawer.evaluate((element) => element.getBoundingClientRect().width)).toBe(settingsWidth + 16);
});

test('runs a query and shows its result', async ({ page }) => {
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('MATCH (n:Person) RETURN n');
  await expect(page.locator('.query-heading kbd')).toHaveText('Ctrl + Enter');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.query-result')).toContainText('1 rows');
  await expect(page.locator('.query-result table')).toBeVisible();
  await expect(page.locator('.query-result th').first()).toHaveCSS('background-color', 'rgb(36, 22, 58)');
  await expect(page.locator('.query-result th').first()).toHaveCSS('color', 'rgb(244, 239, 255)');
  expect(await page.locator('.view-actions button').allTextContents()).toEqual(['Table', 'Graph']);
  await expect(page.getByRole('button', { name: 'JSON', exact: true }).locator('svg')).toHaveCount(1);
  await expect(page.getByRole('button', { name: 'CSV', exact: true }).locator('svg')).toHaveCount(1);
});

test('paginates bounded query results and exports the loaded rows', async ({ page }) => {
  await page.route('**/api/query', async (route) => {
    const request = JSON.parse(route.request().postData() || '{}');
    const offset = request.offset || 0;
    const rows = offset === 0 ? [[1], [2]] : [[3]];
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        columns: ['n'], rows, graph: { nodes: [], relationships: [] }, offset,
        limit: 2, totalRows: 3, hasMore: offset === 0, serverLimit: 1000, truncated: offset === 0,
      }),
    });
  });
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('RETURN 1');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.query-warning')).toContainText('Showing 2 of 3 rows');
  await page.getByRole('button', { name: 'Load more', exact: true }).click();
  await expect(page.locator('.query-result')).toContainText('3 rows');
  await expect(page.locator('.query-warning')).toHaveCount(0);

  const jsonDownload = page.waitForEvent('download');
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await expect((await jsonDownload).suggestedFilename()).toBe('grafqlite-query.json');
  const csvDownload = page.waitForEvent('download');
  await page.getByRole('button', { name: 'CSV', exact: true }).click();
  await expect((await csvDownload).suggestedFilename()).toBe('grafqlite-query.csv');
});

test('adds and edits a node from the inspector', async ({ page }) => {
  await expect(page.getByRole('button', { name: 'Node', exact: true })).toBeEnabled();
  await page.getByRole('button', { name: 'Node', exact: true }).click();
  await expect(page.locator('.node-table')).toBeVisible();
  await expect(page.locator('.inspector')).toBeVisible();
  await page.locator('input[placeholder="Person, Company"]').fill('Person');
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Bob"}');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toContainText('Node added.');
  await expect.poll(() => page.locator('.status').evaluate((element) => element.style.getPropertyValue('--toast-duration'))).toBe('3600ms');
  const toastBox = await page.locator('.status').boundingBox();
  expect(toastBox.width).toBeLessThan(600);
  expect(toastBox.height).toBeLessThan(80);
  expect(toastBox.y).toBeLessThan(100);

  await page.locator('.node-table tbody tr').filter({ hasText: 'Bob' }).click();
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Robert"}');
  await page.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(page.locator('.status')).toContainText('Node saved.');
  await expect(page.locator('.graph-node').filter({ hasText: 'Robert' })).toBeVisible();
});

test('tracks dirty edits and confirms discard when closing the inspector', async ({ page }) => {
  await expect(page.locator('.node-table tbody tr').first()).toBeVisible();
  await page.locator('.node-table tbody tr').first().click();
  await expect(page.locator('.inspector')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Back to table', exact: true }).locator('svg')).toHaveCount(1);
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Unsaved"}');
  await expect(page.locator('.inspector h2')).toHaveText('Node #0*');

  let dialogMessage = '';
  page.once('dialog', async (dialog) => { dialogMessage = dialog.message(); await dialog.dismiss(); });
  await page.locator('.inspector button[aria-label="Close sidebar"]').click();
  expect(dialogMessage).toBe('Discard unsaved changes?');
  await expect(page.locator('.inspector')).toBeVisible();

  page.once('dialog', (dialog) => dialog.accept());
  await page.locator('.inspector button[aria-label="Close sidebar"]').click();
  await expect(page.locator('.inspector')).toHaveCount(0);
});

test('shows validation errors before sending invalid node data', async ({ page }) => {
  await page.getByRole('button', { name: 'Node', exact: true }).click();
  await page.locator('input[placeholder="Person, Company"]').fill('Bad Label');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Invalid label “Bad Label”. Use letters, numbers, or underscores.');

  await page.locator('input[placeholder="Person, Company"]').fill('Person');
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"bad-key":true}');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Invalid property key “bad-key”. Use letters, numbers, or underscores.');

  await page.locator('.json-editor').fill('{"profile":{"active":true}}');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Invalid value for property “profile”.');

  await page.locator('.json-editor').fill('{oops');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Invalid JSON. Check commas, quotes, and brackets.');
});

test('reports query errors in the status region', async ({ page }) => {
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('THIS IS NOT CYPHER');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.status.error')).toBeVisible();
  await expect.poll(() => page.locator('.status.error').evaluate((element) => element.style.getPropertyValue('--toast-duration'))).toBe('6000ms');
});

test('disables mutations and blocks write queries for a read-only database', async ({ page }) => {
  let mutationRequests = 0;
  page.on('request', (request) => {
    if (['POST', 'PATCH', 'DELETE'].includes(request.method()) && request.url().includes('/api/')) mutationRequests += 1;
  });
  await page.route('**/api/overview', async (route) => {
    const response = await route.fetch();
    const overview = await response.json();
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ...overview, readOnly: true }) });
  });
  await page.route('**/api/neighbors*', async (route) => {
    const id = new URL(route.request().url()).searchParams.get('id');
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ graph: { nodes: [{ id, labels: ['Person'], properties: { name: 'Alice' } }], relationships: [] } }),
    });
  });
  await page.reload();

  await expect(page.locator('.readonly-badge')).toHaveText('Read-only database');
  await expect(page.getByRole('button', { name: 'Node', exact: true })).toBeDisabled();

  await page.locator('.node-table tbody tr').first().click();
  await expect(page.getByRole('button', { name: 'Save changes' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Delete node' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Connect to…' })).toBeDisabled();
  await page.keyboard.press('Delete');

  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('CREATE (:Blocked)');
  await page.locator('.cypher-editor').press('Control+Enter');
  await expect(page.locator('.status')).toHaveText('Read-only database: write queries are disabled.');
  expect(mutationRequests).toBe(0);
});

test('loads nothing from other servers', async ({ page, baseURL }) => {
  const others = [];
  const refused = [];
  page.on('request', (request) => {
    if (!request.url().startsWith(baseURL) && !/^(data|blob):/.test(request.url())) others.push(request.url());
  });
  page.on('console', (message) => {
    if (message.text().includes('Content Security Policy')) refused.push(message.text());
  });
  await page.reload();
  await expect(page.locator('.node-table')).toBeVisible();
  await page.locator('.node-table tbody tr').first().click();
  await expect(page.locator('.graph-node').first()).toBeVisible();
  await page.locator('.locale-trigger').click();
  const flags = page.locator('.locale-menu .locale-flag');
  await expect(flags).toHaveCount(2);
  for (const flag of await flags.all()) {
    await expect.poll(() => flag.evaluate((image) => 'naturalWidth' in image && image.naturalWidth)).toBeGreaterThan(0);
  }
  expect(others).toEqual([]);
  expect(refused).toEqual([]);
});
