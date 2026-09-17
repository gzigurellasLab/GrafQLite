import { expect, test } from '@playwright/test';

test.beforeEach(async ({ page }) => {
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Explore' })).toBeVisible();
});

test('runs a query and shows its result', async ({ page }) => {
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('MATCH (n:Person) RETURN n');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.query-result')).toContainText('1 rows');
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
  await page.locator('input[placeholder="Person, Company"]').fill('Person');
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Bob"}');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toContainText('Node added.');

  await page.locator('.graph-node').filter({ hasText: 'Bob' }).click();
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Robert"}');
  await page.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(page.locator('.status')).toContainText('Node saved.');
  await expect(page.locator('.graph-node').filter({ hasText: 'Robert' })).toBeVisible();
});

test('tracks dirty edits and confirms discard when closing the inspector', async ({ page }) => {
  await page.locator('.node-table tbody tr').first().click();
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Unsaved"}');
  await expect(page.getByRole('status', { name: 'Unsaved changes' })).toBeVisible();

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

  await page.locator('.json-editor').fill('{oops');
  await page.getByRole('button', { name: 'Add node', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Invalid JSON. Check commas, quotes, and brackets.');
});

test('changes a relationship type through replacement and can undo a node save', async ({ page }) => {
  await page.getByRole('button', { name: 'Rearrange', exact: true }).click();
  await page.locator('.react-flow__edge').first().click();
  await expect(page.getByRole('button', { name: 'Save', exact: true })).toBeVisible();
  const typeInput = page.locator('.inspector input').first();
  await typeInput.fill('FOLLOWS');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.locator('.status')).toHaveText('Relationship saved.');

  await page.locator('.inspector button[aria-label="Close sidebar"]').click();
  await page.getByRole('button', { name: 'Back to table', exact: true }).click();
  await page.locator('.node-table tbody tr').first().click();
  await page.getByRole('button', { name: 'JSON', exact: true }).click();
  await page.locator('.json-editor').fill('{"name":"Undo target"}');
  await page.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(page.getByRole('button', { name: /Undo node edit/ })).toBeVisible();
  await page.getByRole('button', { name: /Undo node edit/ }).click();
  await expect(page.locator('.status')).toHaveText('Last change undone.');
});

test('reports query errors in the status region', async ({ page }) => {
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('THIS IS NOT CYPHER');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.status.error')).toBeVisible();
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
