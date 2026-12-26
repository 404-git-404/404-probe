// Driven by TestPanelSpeed. Times, from the start of each action:
//   overview  opening the page until the device cards are there
//   graphs    until the last read for the graphs of the cards in view is back
//   content   opening one device's detail until the detail itself has arrived
//   detail    the same until it is shown and every read it made is back
const {chromium} = require(process.env.M02_PLAYWRIGHT);
const {setTimeout: sleep} = require('node:timers/promises');

const runs = Number(process.env.SPEED_RUNS || 20);
const quiet = 600; // no read of the kind for this long: finished
const graphRead = /\/api\/v1\/web\/(agents\/[0-9a-f]{32}\/(resources|network-quality)|batch)/;
const detailRead = /\/api\/v1\/web\/agents\/[0-9a-f]{32}/;

function watch(page, pattern) {
  const state = {pending: new Set(), last: 0, count: 0, failed: 0};
  const done = request => {
    if (state.pending.delete(request)) state.last = Date.now();
  };
  page.on('request', request => {
    if (pattern.test(request.url())) { state.pending.add(request); state.count++; }
  });
  page.on('requestfinished', done);
  page.on('requestfailed', request => { if (state.pending.has(request)) state.failed++; done(request); });
  state.settle = async (from, needOne) => {
    const limit = Date.now() + 60000;
    while (Date.now() < limit) {
      const idle = state.pending.size === 0 && Date.now() - Math.max(state.last, from) >= quiet;
      if (idle && (!needOne || state.count > 0)) return state.last;
      await sleep(10);
    }
    throw new Error(`reads never settled: ${state.pending.size} pending of ${state.count}`);
  };
  return state;
}

const median = values => {
  const sorted = [...values].sort((a, b) => a - b);
  return (sorted[(sorted.length - 1) >> 1] + sorted[sorted.length >> 1]) / 2;
};

async function measure(browser, name, base, headers) {
  const context = await browser.newContext({ignoreHTTPSErrors: true, viewport: {width: 1440, height: 900}, extraHTTPHeaders: headers});
  // SPEED_TRACE: what a detail opening asks for and which events arrive.
  const trace = process.env.SPEED_TRACE === '1';
  if (trace) await context.addInitScript(() => {
    const listen = EventSource.prototype.addEventListener;
    window.__events = [];
    EventSource.prototype.addEventListener = function (type, handler, options) {
      return listen.call(this, type, event => {
        window.__events.push([Date.now(), type, String(event.data || '').slice(0, 90)]);
        return handler.call(this, event);
      }, options);
    };
  });
  let page = await context.newPage();
  // The channel of a panel program needs a moment after it started.
  for (let attempt = 0; ; attempt++) {
    await page.goto(base + '/login');
    await page.fill('#password', process.env.SPEED_PASSWORD);
    await page.click('button[type=submit]');
    try {
      await page.waitForSelector('.agent-card', {timeout: 15000});
      break;
    } catch (error) {
      if (attempt >= 3) throw error;
    }
  }
  await sleep(3000); // fills the browser cache: a returning user
  const samples = {overview: [], graphs: [], content: [], detail: []};
  let reads = 0;
  for (let run = 0; run < runs; run++) {
    await page.close();
    await sleep(500);
    page = await context.newPage();
    const graphs = watch(page, graphRead);
    const start = Date.now();
    await page.goto(base + '/', {waitUntil: 'commit', timeout: 60000});
    await page.waitForSelector('.agent-card', {timeout: 60000});
    samples.overview.push(Date.now() - start);
    samples.graphs.push(await graphs.settle(start, true) - start);
    reads += graphs.count;
    if (graphs.failed) throw new Error(`${name}: ${graphs.failed} graph reads failed`);
    const toggle = page.locator('.agent-card .detail-toggle').nth(run % 6);
    await toggle.scrollIntoViewIfNeeded();
    await sleep(quiet);
    const detail = watch(page, detailRead);
    const log = [];
    let clicked = 0;
    if (trace) {
      const at = () => Date.now() - clicked;
      page.on('request', r => { if (clicked && r.url().includes('/api/')) log.push(['ask', at(), r.url().replace(base, '')]); });
      page.on('requestfinished', r => { if (clicked && r.url().includes('/api/')) log.push(['got', at(), r.url().replace(base, '')]); });
    }
    let content = 0;
    page.on('requestfinished', r => { if (clicked && !content && /\/api\/v1\/web\/agents\/[0-9a-f]{32}$/.test(r.url())) content = Date.now(); });
    clicked = Date.now();
    await toggle.evaluate(node => node.click()); // without the driver's own waiting
    await page.waitForSelector('#device-details[open]', {timeout: 60000});
    const shown = Date.now();
    const last = await detail.settle(clicked, false);
    if (!content) throw new Error(`${name}: the detail was never read`);
    samples.content.push(content - clicked);
    samples.detail.push(Math.max(shown, last) - clicked);
    if (trace && run < 6) {
      const events = await page.evaluate(() => window.__events);
      console.log('TRACE ' + JSON.stringify({way: name, run, ms: Math.max(shown, last) - clicked, shown: shown - clicked, log,
        events: events.filter(e => e[0] >= clicked - 2000).map(e => [e[0] - clicked, e[1], e[2]])}));
    }
  }
  await context.close();
  const result = {};
  for (const [key, values] of Object.entries(samples)) {
    result[key] = {median: median(values), min: Math.min(...values), max: Math.max(...values)};
  }
  console.log('SPEED ' + JSON.stringify({way: name, runs, graph_reads_per_load: reads / runs, ms: result}));
}

(async () => {
  const browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM, args: ['--ignore-certificate-errors']});
  try {
    await measure(browser, 'direct', process.env.DIRECT_URL, {});
    await measure(browser, 'panel', process.env.PANEL_URL, {'X-404-Probe-Worker-Key': process.env.WORKER_KEY});
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exit(1);
});
