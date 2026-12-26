// Driven by TestPanelSpeed. Times, from the start of each action:
//   overview  opening the page until the device cards are there
//   graphs    until the last read for the graphs of the cards in view is back
//   detail    opening one device's detail until it is shown and its reads are back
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
  const samples = {overview: [], graphs: [], detail: []};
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
    const clicked = Date.now();
    await toggle.click();
    await page.waitForSelector('#device-details[open]', {timeout: 60000});
    const shown = Date.now();
    const last = await detail.settle(clicked, false);
    samples.detail.push(Math.max(shown, last) - clicked);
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
