// Browser QA with production templates and loopback-only synthetic responses.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {before, after, test} = require('node:test');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');

const loginTemplate = fs.readFileSync(path.join(__dirname, '../internal/server/web_auth.go'), 'utf8')
  .match(/Parse\(`([\s\S]*?)`\)\)/)[1];
const screens = process.env.V220_CX_S1_SCREENS || process.env.BT_OUT;
const password = 'synthetic-panel-password';
const csrf = 'synthetic-csrf';
const day = 86400000;
const now = Date.UTC(2026, 11, 29, 2, 3);
const object = {name: 'snapshot-2026-12-28.age', size: 12400000, last_modified: Date.UTC(2026, 11, 27, 20)};
let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function loginPage({nearby, checked, failed}) {
  const conditions = {AllowRemember: !nearby, DeviceHint: !nearby, Failed: failed};
  return loginTemplate.replace(/\{\{if \.(\w+)\}\}([\s\S]*?)\{\{end\}\}/g, (_, name, html) => conditions[name] ? html : '')
    .replace('{{.CSRFToken}}', csrf).replace('{{.RememberAttribute}}', checked ? 'checked' : '');
}

async function openFixture(t, {theme, width, nearby = false}) {
  const state = {remembered: false, login: [], confirms: [], deletes: [], restores: [], revokes: [], started: false};
  let token = '';
  let rows = [
    {id: 'current-synthetic-id', device_type: 'phone', device_name: 'iPhone · Safari', current: true,
      last_seen: now, expires_at: now + 30 * day, remembered: true},
    {id: 'tablet-synthetic-id', device_type: 'tablet', device_name: 'iPad · Safari', current: false,
      last_seen: now - 51 * 60000, expires_at: now + 29 * day, remembered: true},
    {id: 'windows-synthetic-id', device_type: 'computer', device_name: 'Windows · Chrome', current: false,
      last_seen: now - 83 * 60000, expires_at: now + day / 2, remembered: false},
    {id: 'nearby', device_type: 'computer', device_name: '就近访问', current: false,
      last_seen: now - day, expires_at: 0, remembered: false, nearby_count: 2},
  ];
  const fixture = await start({n: 1, handle({req, res, url, body, json}) {
    const route = url.pathname;
    const ok = (result, status = 200) => { json(result, status); return true; };
    if (route === '/api/v1/web/session') return ok({csrf_token: csrf, remembered: state.remembered});
    if (route === '/api/v1/web/version') return ok({version: 'v2.2.0', backup_available: true, schema_version: 59});
    if (route === '/api/v1/web/sessions') {
      rows[0].remembered = state.remembered;
      return ok({sessions: rows});
    }
    if (route === '/api/v1/web/sessions/revoke') {
      state.revokes.push(body);
      const current = body.all || rows.some(row => row.current && row.id === body.id);
      rows = body.all ? [] : rows.filter(row => row.id !== body.id);
      return ok({current_ended: current});
    }
    if (route === '/api/v1/web/confirm-password') {
      state.confirms.push({csrf: req.headers['x-csrf-token'], body});
      if (body.password !== password) return ok({error: {code: 'wrong_current', remaining: 4}}, 400);
      token = 'synthetic-confirm-' + state.confirms.length;
      return ok({token});
    }
    if (route.endsWith('/delete') || route === '/api/v1/web/backup/restore') {
      const action = {body, token: req.headers['x-confirm-token']};
      if (state.remembered && action.token !== token) return ok({error: {code: 'password_required'}}, 403);
      token = '';
      if (route.endsWith('/delete')) {
        state.deletes.push(action);
        res.writeHead(204).end();
        return true;
      }
      state.restores.push(action);
      state.started = true;
      return ok({state: 'downloading'}, 202);
    }
    if (route === '/api/v1/web/settings/backup') return ok({enabled: true, keep: 30, next_at: now + day});
    if (route === '/api/v1/web/backup/objects') return ok({objects: [object]});
    if (route === '/api/v1/web/backup/restore/status') return ok({state: state.started ? 'downloading' : 'idle'});
    return false;
  }});
  t.after(() => fixture.close());
  Object.assign(fixture.state.items[0], {name: '阿姆斯特丹', online: false, delete_mode: 'panel_only'});

  const context = await browser.newContext({
    viewport: {width, height: width === 390 ? 844 : width === 820 ? 900 : 960},
    locale: 'zh-CN', timezoneId: 'Asia/Shanghai', colorScheme: theme, hasTouch: width < 1000,
  });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.clock.setFixedTime(now);
  if (width !== 1240) {
    await page.addInitScript(() => Object.defineProperty(Navigator.prototype, 'maxTouchPoints', {get: () => 5}));
  }
  await context.route('**/*', async route => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== fixture.base) return route.abort();
    if (url.pathname === '/skin.css') return route.fulfill({contentType: 'text/css', body: ''});
    if (url.pathname !== '/login') return route.continue();
    const html = (checked, failed) => route.fulfill({contentType: 'text/html', body: loginPage({nearby, checked, failed}),
      status: failed ? 401 : 200});
    if (req.method() === 'GET') return html(false, false);
    const fields = new URLSearchParams(req.postData());
    state.login.push(Object.fromEntries(fields));
    if (fields.get('password') !== password) return html(fields.has('remember'), true);
    state.remembered = !nearby && fields.get('remember') === '1';
    return route.fulfill({status: 303, headers: {location: '/'}});
  });
  return {page, base: fixture.base, state, errors};
}

async function capture(page, name, theme, width) {
  if (!screens) return;
  fs.mkdirSync(screens, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({path: path.join(screens, `${name}-${theme}-${width}.png`), animations: 'disabled'});
}

async function signIn(page, base, remembered) {
  await page.goto(base + '/login');
  await page.locator('#password').fill(password);
  if (remembered) await page.getByText('在这台设备上保持登录 30 天', {exact: true}).click();
  await page.getByRole('button', {name: '登录', exact: true}).click();
  await page.waitForURL(base + '/');
  await page.waitForFunction(() => typeof agents !== 'undefined' && agents.size === 1 && mutationCSRFToken);
}

async function openDelete(page) {
  await page.evaluate(id => deviceDetails.open(id, 'management'), ID(0));
  await page.locator('.delete-agent').click();
  await page.locator('#remove-agent-dialog[open]').waitFor();
}

async function openBackup(page, base) {
  await page.goto(base + '/#backup');
  await page.locator('#backup-restore-list-btn').click();
  await page.locator('#backup-restore-list input[type="radio"]').check();
  await page.locator('#backup-restore-key').fill('SYNTHETIC-RESTORE-PRIVATE-KEY');
}

async function visibleWithoutOverflow(page, selector) {
  const box = await page.locator(selector).boundingBox();
  const viewport = page.viewportSize();
  assert(box && box.x >= 0 && box.x + box.width <= viewport.width && box.y >= 0, selector);
}

for (const theme of ['light', 'dark']) {
  for (const width of [390, 820, 1240]) {
    test(`remembered sign-ins, cancellation and confirmation · ${theme} ${width}`, async t => {
      const {page, base, state, errors} = await openFixture(t, {theme, width});
      await page.goto(base + '/login');
      const checkbox = page.getByRole('checkbox', {name: '在这台设备上保持登录 30 天'});
      assert.equal(await checkbox.isChecked(), false);
      assert((await page.locator('.login-remember').boundingBox()).height >= 44);
      if (width !== 820) await capture(page, 'login', theme, width);
      await page.getByText('在这台设备上保持登录 30 天', {exact: true}).click();
      assert.equal(await checkbox.isChecked(), true);
      await page.locator('#password').fill('wrong');
      await page.getByRole('button', {name: '登录', exact: true}).click();
      await page.getByText('密码不正确。', {exact: true}).waitFor();
      assert.equal(await checkbox.isChecked(), true);
      assert.equal(state.login[0].multi_touch, width === 1240 ? '0' : '1');
      await page.locator('#password').fill(password);
      await page.getByRole('button', {name: '登录', exact: true}).click();
      await page.waitForURL(base + '/');
      const beforePassword = await page.locator('[data-settings="sessions"]').evaluate(node => node.nextElementSibling.dataset.settings);
      assert.equal(beforePassword, 'password');
      await page.goto(base + '/#sessions');
      const rows = page.locator('#sessions-list li');
      await rows.nth(3).waitFor();
      assert.equal(await rows.first().locator('.session-current').textContent(), '本机');
      assert.match(await rows.first().textContent(), /刚刚使用 · 保持到 1 月 28 日/);
      assert.match(await rows.nth(2).textContent(), /今天 08:40 · 30 分钟不用就退出/);
      assert.match(await rows.nth(3).textContent(), /就近访问 · 2 个登录/);
      await visibleWithoutOverflow(page, '#sessions-list');
      if (width !== 820) await capture(page, 'sessions', theme, width);
      const other = rows.nth(1).getByRole('button');
      await other.click();
      assert.equal(await other.textContent(), '确认退出');
      assert.equal(state.revokes.length, 0);
      await other.click();
      await page.waitForFunction(() => document.querySelectorAll('#sessions-list li').length === 3);
      assert.equal(new URL(page.url()).hash, '#sessions');

      await page.goto(base);
      await page.waitForFunction(() => typeof agents !== 'undefined' && agents.size === 1 && mutationCSRFToken);
      await openDelete(page);
      const deletePassword = page.locator('#remove-agent-password');
      assert((await deletePassword.evaluate(el => parseFloat(getComputedStyle(el).fontSize))) >= 16);
      await visibleWithoutOverflow(page, '#remove-agent-dialog');
      if (width === 1240) await capture(page, 'delete', theme, width);
      await deletePassword.fill(password);
      await page.locator('#remove-agent-cancel').click();
      assert.equal(state.deletes.length, 0);
      await page.locator('.delete-agent').click();
      const deleteButton = page.getByRole('button', {name: '确认删除'});
      await deletePassword.fill('wrong');
      await deleteButton.click();
      await page.locator('#remove-agent-error').filter({hasText: '密码不正确，还能试 4 次'}).waitFor();
      assert.equal(state.deletes.length, 0);
      await deletePassword.fill(password);
      await deleteButton.click();
      await page.locator('#remove-agent-dialog').waitFor({state: 'hidden'});
      assert.equal(state.deletes.length, 1);
      assert.match(state.deletes[0].token, /^synthetic-confirm-/);
      assert.deepEqual(state.deletes[0].body, {name: '阿姆斯特丹', delete_mode: 'panel_only'});

      await openBackup(page, base);
      const restoreButton = page.locator('#backup-restore-submit');
      const dialog = page.locator('#backup-restore-password-dialog');
      await restoreButton.click();
      await dialog.waitFor();
      assert.match(await dialog.textContent(), /2026-12-28 04:00/);
      const restorePassword = dialog.locator('input[type="password"]');
      assert((await restorePassword.evaluate(el => parseFloat(getComputedStyle(el).fontSize))) >= 16);
      await visibleWithoutOverflow(page, '#backup-restore-password-dialog');
      if (width === 820) await capture(page, 'restore', theme, width);
      await restorePassword.fill(password);
      await dialog.getByRole('button', {name: '取消'}).click();
      assert.equal(state.restores.length, 0);
      assert.equal(await page.locator('#backup-restore-key').inputValue(), 'SYNTHETIC-RESTORE-PRIVATE-KEY');
      await restoreButton.click();
      await restorePassword.fill('wrong');
      await dialog.getByRole('button', {name: '恢复', exact: true}).click();
      await dialog.getByRole('alert').filter({hasText: '密码不正确，还能试 4 次'}).waitFor();
      assert.equal(state.restores.length, 0);
      await restorePassword.fill(password);
      const restored = page.waitForResponse(res => res.url().endsWith('/backup/restore') && res.request().method() === 'POST');
      await dialog.getByRole('button', {name: '恢复', exact: true}).click();
      await dialog.waitFor({state: 'hidden'});
      await restored;
      assert.equal(state.restores.length, 1);
      assert.equal(state.restores[0].body.object, object.name);
      assert.match(state.restores[0].token, /^synthetic-confirm-/);
      assert(state.confirms.every(request => request.csrf === csrf));

      await page.goto(base + '/#sessions');
      await rows.first().waitFor();
      const logout = width === 390 ? rows.first().getByRole('button') : page.locator('#sessions-revoke-all');
      await logout.click();
      assert.equal(state.revokes.length, 1);
      await logout.click();
      await page.waitForURL(base + '/login');
      assert.deepEqual(state.revokes[1], width === 390 ? {id: 'current-synthetic-id'} : {all: true});
      assert.deepEqual(errors, []);
    });
  }
}

test('ordinary sessions keep double confirmation, nearby login omits remember control', async t => {
  const {page, base, state, errors} = await openFixture(t, {theme: 'light', width: 820, nearby: true});
  await page.goto(base + '/login');
  assert.equal(await page.locator('input[name="remember"]').count(), 0);
  await signIn(page, base, false);
  await openDelete(page);
  assert.equal(await page.locator('#remove-agent-password').isVisible(), false);
  await page.locator('#remove-agent-confirm').click();
  assert.equal(await page.locator('#remove-agent-confirm').textContent(), '再点一次确认');
  assert.equal(state.deletes.length, 0);
  await page.locator('#remove-agent-confirm').click();
  await page.locator('#remove-agent-dialog').waitFor({state: 'hidden'});
  assert.equal(state.deletes.length, 1);
  assert.equal(state.deletes[0].token, undefined);

  await openBackup(page, base);
  await page.locator('#backup-restore-submit').click();
  assert.equal(await page.locator('#backup-restore-submit').textContent(), '再点一次确认');
  assert.equal(state.restores.length, 0);
  const submitted = page.waitForResponse(res => res.url().endsWith('/backup/restore') && res.request().method() === 'POST');
  await page.locator('#backup-restore-submit').click();
  await submitted;
  assert.equal(state.restores.length, 1);
  assert.equal(state.restores[0].token, undefined);
  assert.deepEqual(state.confirms, []);
  assert.deepEqual(errors, []);
});
