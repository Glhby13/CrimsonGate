import { test, expect } from '@grafana/plugin-e2e';

// CI has no Oracle database: these tests cover rendering and the backend's validation path.

test('smoke: renders the connection settings', async ({
  createDataSourceConfigPage,
  readProvisionedDataSource,
  page,
}) => {
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  await createDataSourceConfigPage({ type: ds.type });

  await expect(page.getByRole('radiogroup', { name: 'Connection type' })).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'Host' })).toBeVisible();
  await expect(
    page.getByRole('spinbutton', { name: 'Port' }).or(page.getByRole('textbox', { name: 'Port' }))
  ).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'Service name' })).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'User' })).toBeVisible();
  await expect(page.getByLabel('Password', { exact: true })).toBeVisible();
});

test('switching connection type shows the matching field', async ({
  createDataSourceConfigPage,
  readProvisionedDataSource,
  page,
}) => {
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  await createDataSourceConfigPage({ type: ds.type });
  const connectionType = page.getByRole('radiogroup', { name: 'Connection type' });

  await connectionType.getByRole('radio', { name: 'TNS descriptor' }).click({ force: true });
  await expect(page.getByRole('textbox', { name: 'TNS connect descriptor' })).toBeVisible();
  await expect(page.getByRole('textbox', { name: 'Host' })).toBeHidden();

  await connectionType.getByRole('radio', { name: 'SID' }).click({ force: true });
  await expect(page.getByRole('textbox', { name: 'SID' })).toBeVisible();
});

test('"Save & test" fails with a clear error when settings are incomplete', async ({
  createDataSourceConfigPage,
  readProvisionedDataSource,
  page,
}) => {
  const ds = await readProvisionedDataSource({ fileName: 'datasources.yml' });
  const configPage = await createDataSourceConfigPage({ type: ds.type });
  await page.getByRole('textbox', { name: 'Host' }).fill('db.invalid');
  await page.getByRole('textbox', { name: 'Service name' }).fill('ORCLPDB1');

  await expect(configPage.saveAndTest()).not.toBeOK();
  await expect(configPage).toHaveAlert('error');
});
