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

test('adds and edits a node from the inspector', async ({ page }) => {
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

test('reports query errors in the status region', async ({ page }) => {
  await page.getByRole('button', { name: 'Query', exact: true }).click();
  await page.locator('.cypher-editor').fill('THIS IS NOT CYPHER');
  await page.getByRole('button', { name: 'Run' }).click();
  await expect(page.locator('.status.error')).toBeVisible();
});
