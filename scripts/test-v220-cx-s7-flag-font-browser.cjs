'use strict';

const assert = require('node:assert/strict');
const {execFileSync} = require('node:child_process');
const {createHash} = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {setTimeout: delay} = require('node:timers/promises');
const {chromium} = require(process.env.M02_PLAYWRIGHT);
const {listen} = require('./lib/browser-safe-port.cjs');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');

const root = path.resolve(__dirname, '../web/static');
const fontPath = '/vendor/flag-font/TwemojiCountryFlags.woff2';
const windows = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36';
const now = Date.now();
const names = {device: 'Aurora', group: 'North', selector: 'Transit', exit: 'Edge'};
const flags = {device: '🇨🇦 Aurora', group: '🇪🇺 North', selector: '🇺🇸 Transit', exit: '🇯🇵 Edge'};
const csp = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";
const mimes = {'.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.woff2': 'font/woff2'};
const hash = bytes => createHash('sha256').update(bytes).digest('hex');

let browser;
let tls;

before(async () => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'cx-s7-tls-'));
  try {
    const key = path.join(directory, 'key.pem');
    const cert = path.join(directory, 'cert.pem');
    execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', key, '-out', cert,
      '-days', '1', '-subj', '/CN=localhost', '-addext', 'subjectAltName=IP:127.0.0.1'], {stdio: 'ignore'});
    const publicKey = execFileSync('openssl', ['x509', '-in', cert, '-pubkey', '-noout']);
    const der = execFileSync('openssl', ['pkey', '-pubin', '-outform', 'der'], {input: publicKey});
    tls = {key: fs.readFileSync(key), cert: fs.readFileSync(cert)};
    browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM,
      ignoreDefaultArgs: ['--hide-scrollbars'], args: [
        `--ignore-certificate-errors-spki-list=${createHash('sha256').update(der).digest('base64')}`]});
  } finally {
    fs.rmSync(directory, {recursive: true, force: true});
  }
});
after(async () => browser?.close());

function staticFiles(source) {
  const files = new Map();
  const raw = fs.readFileSync(path.join(source, 'index.html'), 'utf8');
  const asset = name => {
    const bytes = name === 'skin.css' ? Buffer.from(':root{}') : fs.readFileSync(path.join(source, name));
    const url = name === 'skin.css' ? '/skin.css' : `/assets/${hash(bytes)}/${name}`;
    files.set(url, bytes);
    return url;
  };
  const rewritten = raw.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g, (_, attribute, name) => `${attribute}${asset(name)}"`);
  const version = hash(rewritten);
  const html = rewritten.replace('<meta name="dashboard-shell" content="">', `<meta name="dashboard-shell" content="${version}">`);
  const db = asset('dashboard-snapshot-db.js');
  const worker = fs.readFileSync(path.join(source, 'sw.js'), 'utf8').replace('/dashboard-snapshot-db.js', db);
  return {source, files, html, worker, version};
}

async function fixture(t, {withFlags = true} = {}) {
  const labels = withFlags ? flags : names;
  let assets = staticFiles(root);
  const mock = await start({n: 6, async handle({req, res, url, json}) {
    const pathname = url.pathname;
    const send = (type, body, cache = 'private, no-cache') => {
      res.writeHead(200, {'Content-Type': type, 'Cache-Control': cache, ETag: `"${hash(body)}"`});
      res.end(body);
      return true;
    };
    if (pathname === '/' || pathname === '/index.html') {
      res.setHeader('Content-Security-Policy', csp);
      return send('text/html; charset=utf-8', assets.html, 'no-store');
    }
    if (pathname === '/sw.js') return send('text/javascript', assets.worker);
    const file = assets.files.get(pathname);
    if (file) return send(mimes[path.extname(pathname)], file, pathname.startsWith('/assets/') ? 'public, max-age=31536000, immutable' : undefined);
    if (pathname === fontPath || pathname === '/score-stamps.svg' || /^\/vendor\/(?:flag-icons|card-icons)\/[\w/-]+\.svg$/.test(pathname)) {
      const local = path.join(assets.source, pathname.slice(1));
      if (fs.existsSync(local)) return send(mimes[path.extname(pathname)], fs.readFileSync(local));
    }
    if (pathname === '/api/v1/web/session') {
      json({csrf_token: 'synthetic-csrf', principal: 'admin', expires_at: now + 3600000});
      return true;
    }
    if (pathname === '/api/v1/web/panel') { json({enabled: false}); return true; }
    if (pathname === '/api/v1/web/jobs') { json({items: []}); return true; }
    if (pathname === '/api/v1/web/clock') { json({cities: []}); return true; }
    if (pathname === '/api/v1/web/network-quality/fleet') {
      const machines = mock.state.items.map(agent => ({agent_id: agent.agent_id, name: agent.name,
        status: agent.online ? 'online' : 'offline', objects: [], lines: []}));
      json({start: now - 86400000, end: now, now, machines});
      return true;
    }
    if (pathname.endsWith('/outbound-graph')) {
      const id = pathname.split('/').at(-2);
      const selectors = mock.state.items.find(agent => agent.agent_id === id)?.outbounds.selectors || [];
      const nodes = selectors.flatMap(group => [
        {...group, type: 'selector'},
        ...group.choices.map(name => ({name, type: name === 'Direct' ? 'direct' : 'vless', delay_ms: 35})),
      ]);
      json({configured: true, available: true, status: 'connected', stale: false, graph_state: 'ok', order_source: 'config',
        updated_at: now - 120000, checked_at: now - 120000, graph: {nodes}});
      return true;
    }
    return false;
  }});
  mock.state.groups[0].name = labels.group;
  mock.state.items[0].name = labels.device;
  mock.state.items[0].search_fields = [labels.device];
  mock.state.items[0].outbounds.selectors = [{name: labels.selector, current: 'Direct', choices: ['Direct', labels.exit]}];

  let connected = true;
  const proxy = https.createServer(tls, (request, response) => {
    if (!connected) { response.destroy(); return; }
    const upstream = http.request(mock.base + request.url, {method: request.method, headers: request.headers}, result => {
      response.writeHead(result.statusCode, result.headers);
      result.pipe(response);
    });
    upstream.on('error', () => response.destroy());
    response.on('close', () => upstream.destroy());
    request.pipe(upstream);
  });
  const port = await listen(proxy);
  t.after(() => { proxy.closeAllConnections(); proxy.close(); mock.close(); });
  return {origin: `https://127.0.0.1:${port}`, mock, labels, useRoot: source => { assets = staticFiles(source); },
    disconnect() { connected = false; proxy.closeAllConnections(); }};
}

async function open(t, f, {userAgent = windows, width = 1440, height = 960, mobile = false, worker = 'block', freeze = false, theme = 'dark'} = {}) {
  const context = await browser.newContext({viewport: {width, height}, userAgent, isMobile: mobile, hasTouch: mobile,
    reducedMotion: 'reduce', colorScheme: theme, locale: 'zh-CN', timezoneId: 'UTC', serviceWorkers: worker});
  t.after(() => context.close());
  await context.addInitScript(theme => {
    localStorage.setItem('404-probe.theme.v1', theme);
    localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
    if (navigator.connection) Object.defineProperty(navigator.connection, 'saveData', {value: true});
  }, theme);
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  if (freeze) await page.clock.setFixedTime(now);
  const go = async (suffix = '') => {
    await page.goto(`${f.origin}/${suffix}`, {waitUntil: 'domcontentloaded'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  };
  return {page, context, go};
}

async function fontAssertion(page, context) {
  const cdp = await context.newCDPSession(page);
  await cdp.send('DOM.enable');
  await cdp.send('CSS.enable');
  const bundled = font => font.isCustomFont && font.glyphCount > 0 && /Twemoji/i.test(font.familyName);
  const platformFonts = async nodeId => (await cdp.send('CSS.getPlatformFontsForNode', {nodeId})).fonts;
  async function measure(locator) {
    const info = await locator.evaluate(async node => {
      node.getBoundingClientRect();
      await document.fonts.ready;
      node.setAttribute('data-s7-font-probe', '');
      return {tag: node.tagName, stack: getComputedStyle(node).fontFamily,
        faces: [...document.fonts].map(face => [face.family, face.status])};
    });
    try {
      const {root: document} = await cdp.send('DOM.getDocument', {pierce: true});
      const {nodeId} = await cdp.send('DOM.querySelector', {nodeId: document.nodeId, selector: '[data-s7-font-probe]'});
      if (!nodeId) return {fonts: [], ...info};
      const fonts = await platformFonts(nodeId);
      if (!fonts.some(bundled) && ['INPUT', 'SELECT'].includes(info.tag)) {
        const {node} = await cdp.send('DOM.describeNode', {nodeId, depth: -1, pierce: true});
        const textParents = [];
        function visit(child) {
          if (child.children?.some(item => item.nodeType === 3)) textParents.push(child.backendNodeId);
          for (const item of [...(child.children || []), ...(child.shadowRoots || [])]) visit(item);
        }
        for (const shadow of node.shadowRoots || []) visit(shadow);
        if (textParents.length) {
          const {nodeIds} = await cdp.send('DOM.pushNodesByBackendIdsToFrontend', {backendNodeIds: textParents});
          for (const id of nodeIds.filter(Boolean)) fonts.push(...await platformFonts(id));
        }
      }
      return {fonts, ...info};
    } catch (error) {
      if (!error.message.includes('Could not find node with given id')) throw error;
      return {fonts: [], ...info};
    } finally {
      await page.locator('[data-s7-font-probe]').evaluateAll(nodes => nodes.forEach(node => node.removeAttribute('data-s7-font-probe')));
    }
  }
  return async (locator, label) => {
    await locator.waitFor({state: 'visible'});
    let result;
    for (let attempt = 0; attempt < 6; attempt++) {
      result = await measure(locator);
      if (result.fonts.some(bundled)) return;
      await delay(60);
    }
    assert.fail(`${label}: ${JSON.stringify(result)}`);
  };
}

test('Windows shapes flags with the bundled face across dashboard views and controls', async t => {
  const f = await fixture(t);
  const {page, context, go} = await open(t, f);
  const usesFlags = await fontAssertion(page, context);
  await go();
  const card = page.locator(`#agents .agent-card[data-agent-id="${ID(0)}"]`);
  await usesFlags(card.getByRole('heading', {name: flags.device}), 'full device card');
  await usesFlags(page.locator('#dashboard-groups .dashboard-options button').filter({hasText: flags.group}), 'sidebar custom group');
  await card.locator('.detail-toggle').click();
  await usesFlags(page.locator('#device-details .details-title-line strong'), 'device details header');
  await page.keyboard.press('Escape');
  await card.locator('.selector-trigger').click();
  const picker = page.locator('#selector-popover');
  await usesFlags(picker.getByText(flags.selector, {exact: true}), 'outbound picker group');
  const select = picker.locator('select').first();
  await select.selectOption(flags.exit);
  await usesFlags(select, 'collapsed native outbound select');
  await select.selectOption('Direct');
  await page.keyboard.press('Escape');
  await page.locator('[data-view="compact"]').click();
  await usesFlags(page.locator('.compact-name').filter({hasText: flags.device}), 'compact device card');
  await page.locator('[data-view="list"]').click();
  await usesFlags(page.locator('.banner-name').filter({hasText: flags.device}), 'device list');
  const search = page.locator('#dashboard-search');
  await search.fill('🇨🇦');
  await usesFlags(search, 'sidebar search text');
  await search.fill('');
  await page.locator('#dashboard-network').click();
  await usesFlags(page.locator('.net-machine-link').filter({hasText: flags.device}), 'network status');
  await go(`#outbounds/${ID(0)}`);
  await usesFlags(page.locator('.ob-node-title').filter({hasText: flags.selector}), 'outbound canvas group');
  await usesFlags(page.locator('.ob-exit-name').filter({hasText: flags.exit}), 'outbound drawer exit');
  if (process.env.BT_OUT) await page.screenshot({path: path.join(process.env.BT_OUT, 'outbound-canvas.png'), animations: 'disabled'});
});

test('no font transfer without flags or on Apple UAs and Firefox on Windows', async t => {
  const cases = [
    {name: 'Windows without flags', userAgent: windows, withFlags: false},
    {name: 'iPhone', mobile: true, width: 390, userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_6 like Mac OS X) AppleWebKit/605.1.15 Version/18.6 Mobile/15E148 Safari/604.1'},
    {name: 'iPad', mobile: true, width: 820, userAgent: 'Mozilla/5.0 (iPad; CPU OS 18_6 like Mac OS X) AppleWebKit/605.1.15 Version/18.6 Mobile/15E148 Safari/604.1'},
    {name: 'Mac', userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/144.0.0.0 Safari/537.36'},
    {name: 'Windows Firefox', userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:146.0) Gecko/20100101 Firefox/146.0'},
  ];
  for (const {name, withFlags, ...profile} of cases) {
    const f = await fixture(t, {withFlags});
    const {page, context, go} = await open(t, f, profile);
    await go();
    await page.getByText(f.labels.device, {exact: true}).first().waitFor({state: 'visible'});
    const faces = await page.evaluate(async () => {
      await document.fonts.ready;
      return [...document.fonts].filter(font => font.family.replace(/["']/g, '') === 'Probe Flags').map(font => font.status);
    });
    assert.deepEqual(faces, withFlags === false ? ['unloaded'] : [], name);
    assert.equal(f.mock.requests.filter(request => request.path === fontPath).length, 0, name);
    await context.close();
  }
});

test('the service worker caches the font and an offline reopen still shapes the flag', async t => {
  const f = await fixture(t);
  const {page, context, go} = await open(t, f, {worker: 'allow'});
  const usesFlags = await fontAssertion(page, context);
  await go();
  const cardName = page.locator(`#agents .agent-card[data-agent-id="${ID(0)}"]`).getByRole('heading', {name: flags.device});
  await usesFlags(cardName, 'online device card');
  // The first visit can draw its flags before the worker takes over, which leaves the font uncached
  // until the next visit. Visit again through the worker.
  await page.waitForFunction(() => Boolean(navigator.serviceWorker.controller));
  await page.reload();
  await usesFlags(cardName, 'second visit');
  // waitForFunction does not wait for a promise, so poll from here.
  for (const end = Date.now() + 20000; ; await new Promise(resolve => setTimeout(resolve, 100))) {
    const ready = await page.evaluate(async font => Boolean(navigator.serviceWorker.controller &&
      (await DashboardSnapshotDB.read(true)).data?.dashboard?.items?.length &&
      await (await caches.open('404-probe-shell-v1')).match('/') &&
      await (await caches.open('404-probe-pictures-v1')).match(font)), fontPath);
    if (ready) break;
    assert.ok(Date.now() < end, 'the worker keeps the shell, the snapshot and the font');
  }
  assert.ok(f.mock.requests.some(request => request.path === fontPath));
  f.disconnect();
  await page.close();
  const reopened = await context.newPage();
  const usesOfflineFlags = await fontAssertion(reopened, context);
  const fontResponses = [];
  const fontFailures = [];
  reopened.on('response', response => {
    if (new URL(response.url()).pathname === fontPath) {
      fontResponses.push({status: response.status(), worker: response.fromServiceWorker()});
    }
  });
  reopened.on('requestfailed', request => {
    if (new URL(request.url()).pathname === fontPath) fontFailures.push(request.failure());
  });
  await reopened.goto(`${f.origin}/`, {waitUntil: 'domcontentloaded'});
  try {
    await usesOfflineFlags(reopened.locator(`#agents .agent-card[data-agent-id="${ID(0)}"]`).getByRole('heading', {name: flags.device}), 'offline device card');
  } catch (error) {
    const cache = await reopened.evaluate(async font => {
      const cached = await (await caches.open('404-probe-pictures-v1')).match(font);
      return {controlled: Boolean(navigator.serviceWorker.controller), type: cached?.type, size: cached ? (await cached.arrayBuffer()).byteLength : 0};
    }, fontPath);
    throw new Error(`${error.message}; font request: ${JSON.stringify({fontResponses, fontFailures, cache})}`, {cause: error});
  }
});

test('1440 desktop home renders pixel-identically without flags', {skip: !process.env.V220_CX_S7_BASE}, async t => {
  const f = await fixture(t, {withFlags: false});
  const previous = fs.mkdtempSync(path.join(os.tmpdir(), 'cx-s7-base-'));
  t.after(() => fs.rmSync(previous, {recursive: true, force: true}));
  const archive = execFileSync('git', ['archive', process.env.V220_CX_S7_BASE, 'web/static'], {maxBuffer: 16 * 1024 * 1024});
  execFileSync('tar', ['-xf', '-', '-C', previous], {input: archive});
  for (const file of fs.readdirSync(root).filter(name => name.endsWith('.css'))) {
    const current = fs.readFileSync(path.join(root, file), 'utf8');
    const old = fs.readFileSync(path.join(previous, 'web/static', file), 'utf8');
    assert.equal(current.replaceAll('"Probe Flags", ', ''), old, file);
  }
  const screenshots = [];
  for (const source of [path.join(previous, 'web/static'), root]) {
    f.useRoot(source);
    const {page, context, go} = await open(t, f, {freeze: true, theme: 'light'});
    const frames = [];
    // A new document can paint its backdrop layers in a different order as
    // cards load. Sample three settled loads so the comparison can match them.
    for (let attempt = 0; attempt < 3; attempt++) {
      await page.goto('about:blank');
      await go();
      await page.locator('#agents .agent-card').first().waitFor({state: 'visible'});
      await page.locator('#stream.live').waitFor({state: 'attached'});
      await page.waitForFunction(() => {
        const rows = [...document.querySelectorAll('#agents .nq7-rows')].filter(node => {
          const box = node.getBoundingClientRect();
          return box.height && box.top >= 0 && box.bottom <= innerHeight;
        });
        return rows.length && rows.every(node => !node.innerText.includes('读取中'));
      });
      await page.evaluate(async () => {
        await document.fonts.ready;
        await Promise.allSettled([...document.images].filter(image => image.loading !== 'lazy').map(image => image.decode()));
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      });
      frames.push(await page.screenshot({animations: 'disabled'}));
      if (screenshots[0]?.some(before => frames.at(-1).equals(before))) break;
    }
    screenshots.push(frames);
    await context.close();
  }
  const [baselines, candidates] = screenshots;
  const exact = candidates.some(candidate => baselines.some(baseline => candidate.equals(baseline)));
  if (!exact && process.env.BT_OUT) {
    fs.writeFileSync(path.join(process.env.BT_OUT, 'before-home.png'), baselines[0]);
    fs.writeFileSync(path.join(process.env.BT_OUT, 'after-home.png'), candidates[0]);
  }
  assert.ok(exact, 'desktop 1440 home screenshot differs');
  console.log('Desktop 1440 home: byte-identical PNG');
});
