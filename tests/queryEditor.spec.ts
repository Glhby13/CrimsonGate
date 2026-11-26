import { test, expect } from '@grafana/plugin-e2e';

// CI has no Oracle database, so metadata lookups fail; the editor must still render and switch modes.

test('smoke: renders the query editor in builder mode', async ({ panelEditPage, readProvisionedDataSource }) => {
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  await panelEditPage.datasource.set(ds.name);
  const row = panelEditPage.getQueryEditorRow('A');

  await expect(row.getByTestId('crimsongate-query-editor')).toBeVisible();
  await expect(row.getByRole('radio', { name: 'Builder' })).toBeChecked();
  await expect(row.getByRole('radio', { name: 'Code' })).toBeVisible();
});

test('switches to the code editor', async ({ panelEditPage, readProvisionedDataSource, selectors }) => {
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  await panelEditPage.datasource.set(ds.name);
  const row = panelEditPage.getQueryEditorRow('A');

  await row.getByRole('radio', { name: 'Code' }).click({ force: true });
  await expect(row.getByRole('radio', { name: 'Code' })).toBeChecked();
  await expect(panelEditPage.getByGrafanaSelector(selectors.components.CodeEditor.container)).toBeVisible();
});
