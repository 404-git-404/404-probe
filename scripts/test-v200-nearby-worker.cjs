'use strict';

// The nearby panel's Worker (internal/nearby/worker/worker.mjs) against fake
// machines: which one is chosen, what is retried, what is sent and shown.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {test, beforeEach, afterEach, mock} = require('node:test');
const {pathToFileURL} = require('node:url');

const workerPath = path.join(__dirname, '..', 'internal', 'nearby', 'worker', 'worker.mjs');
const load = () => import(pathToFileURL(workerPath).href);

const KEY = 'k'.repeat(43);
const replicas = [
  {node: 'lax', url: 'https://panel-lax.example.com', lat: 34.05, lon: -118.24},
  {node: 'fra', url: 'https://panel-fra.example.com', lat: 50.11, lon: 8.68},
  {node: 'nrt', url: 'https://panel-nrt.example.com', lat: 35.68, lon: 139.69},
];
const env = {WORKER_KEY: KEY, REPLICAS: JSON.stringify(replicas), AGENT_ORIGIN: 'https://agent.example.com', VERSION: 'abc123'};
const tokyo = {latitude: '35.6', longitude: '139.7', city: 'Tokyo', country: 'JP'};
const paris = {latitude: '48.85', longitude: '2.35'};

const realFetch = globalThis.fetch;
let calls;
let machines; // host -> (call) => Response | Promise

beforeEach(() => {
  calls = [];
  machines = {};
  for (const r of replicas) machines[new URL(r.url).host] = (call) => answer(r.node, call);
  globalThis.fetch = async (url, init = {}) => {
    const parsed = new URL(url);
    const call = {
      host: parsed.host, path: parsed.pathname, search: parsed.search, method: init.method,
      headers: new Headers(init.headers), signal: init.signal, redirect: init.redirect,
    };
    if (init.body) call.body = await new Response(init.body).text();
    calls.push(call);
    return machines[parsed.host](call);
  };
});
afterEach(() => {
  globalThis.fetch = realFetch;
  mock.timers.reset();
});

function answer(node, call, status = call.path === '/healthz' ? 204 : 200) {
  return new Response(status === 204 ? null : `from ${node}`, {status, headers: {'X-404-Probe-Node': node}});
}
const refused = () => { throw new TypeError('connect refused'); };
const edgeError = (status) => () => new Response('edge error', {status});

async function visit(pathname, {method = 'GET', cf = tokyo, headers = {}, body, environment = env} = {}) {
  const {default: worker} = await load();
  const init = {method, headers};
  if (body !== undefined) {
    init.body = body;
    if (typeof body !== 'string') init.duplex = 'half';
  }
  const request = new Request(`https://panel.example.com${pathname}`, init);
  Object.defineProperty(request, 'cf', {value: cf});
  return worker.fetch(request, environment);
}
const hosts = () => calls.map((c) => `${c.method} ${c.host.split('.')[0].slice(6)}${c.path}`);
const posted = (body) => ({method: 'POST', body, headers: {'Content-Length': String(Buffer.byteLength(body))}});

test('the nearest machine by coordinates, the list order without them', async () => {
  for (const [cf, node] of [[tokyo, 'nrt'], [paris, 'fra'], [{latitude: '37', longitude: '-122'}, 'lax'], [{}, 'lax']]) {
    const response = await visit('/settings.html?a=1', {cf});
    assert.equal(await response.text(), `from ${node}`);
  }
  assert.deepEqual(calls[0].search, '?a=1');
  assert.equal(calls[0].redirect, 'manual');
});

test('the visitor cannot bring its own key or send time', async () => {
  const forged = {'X-404-Probe-Worker-Key': 'forged', 'X-404-Sent-At': '1', Cookie: 's=1'};
  await visit('/api/v1/agents', {headers: forged});
  assert.equal(calls[0].headers.get('X-404-Probe-Worker-Key'), KEY);
  assert.equal(calls[0].headers.get('X-404-Sent-At'), null);
  assert.equal(calls[0].headers.get('Cookie'), 's=1');
  calls = [];
  const before = Date.now();
  await visit('/api/v1/agents', {...posted('{}'), headers: {...forged, 'Content-Length': '2'}});
  for (const call of calls.filter((c) => c.method === 'POST')) {
    assert.equal(call.headers.get('X-404-Probe-Worker-Key'), KEY);
    assert.ok(Number(call.headers.get('X-404-Sent-At')) >= before);
  }
});

test('a read moves on when a machine cannot answer', async () => {
  machines['panel-nrt.example.com'] = refused;
  machines['panel-lax.example.com'] = edgeError(502);
  const response = await visit('/api/v1/agents');
  assert.equal(await response.text(), 'from fra');
  assert.deepEqual(hosts(), ['GET nrt/api/v1/agents', 'GET lax/api/v1/agents', 'GET fra/api/v1/agents']);
});

test('an error that the panel itself answered is passed on', async () => {
  machines['panel-nrt.example.com'] = (call) => answer('nrt', call, 503);
  const response = await visit('/api/v1/agents');
  assert.equal(response.status, 503);
  assert.equal(calls.length, 1);
});

test('a read waits three seconds for the response headers', async () => {
  mock.timers.enable({apis: ['setTimeout']});
  machines['panel-nrt.example.com'] = (call) => new Promise((_, reject) => {
    call.signal.addEventListener('abort', () => reject(new Error('aborted')));
  });
  const pending = visit('/');
  while (calls.length < 1) await new Promise((r) => setImmediate(r));
  mock.timers.tick(2999);
  await new Promise((r) => setImmediate(r));
  assert.equal(calls.length, 1);
  mock.timers.tick(1);
  assert.equal(await (await pending).text(), 'from lax');
});

test('when no machine answers, a page in Chinese gives the original address', async () => {
  for (const host of Object.keys(machines)) machines[host] = edgeError(530);
  const page = await visit('/');
  assert.equal(page.status, 503);
  const text = await page.text();
  assert.match(text, /面板暂时打不开/);
  assert.match(text, /https:\/\/agent\.example\.com/);
  const api = await visit('/api/v1/agents');
  assert.match((await api.json()).error.message, /agent\.example\.com/);
  for (const body of [text]) {
    assert.doesNotMatch(body, /panel-(lax|fra|nrt)/);
    assert.ok(!body.includes(KEY));
  }
});

test('a write probes the near machine and is sent once', async () => {
  const response = await visit('/api/v1/nodes', posted('{"a":1}'));
  assert.equal(response.status, 200);
  assert.deepEqual(hosts(), ['GET nrt/healthz', 'POST nrt/api/v1/nodes']);
  assert.equal(calls[0].headers.get('X-404-Probe-Worker-Key'), KEY);
  assert.equal(calls[1].body, '{"a":1}');
});

test('a write goes elsewhere when the near machine does not look well', async () => {
  machines['panel-nrt.example.com'] = edgeError(530);
  await visit('/api/v1/nodes', posted('{}'));
  assert.deepEqual(hosts(), ['GET nrt/healthz', 'GET lax/healthz', 'POST lax/api/v1/nodes']);
});

test('a write with an unclear outcome is not repeated', async () => {
  for (const broken of [edgeError(502), refused, edgeError(524)]) {
    calls = [];
    machines['panel-nrt.example.com'] = (call) => (call.path === '/healthz' ? answer('nrt', call) : broken());
    const response = await visit('/api/v1/nodes', posted('{}'));
    assert.equal(response.status, 504);
    assert.deepEqual(await response.json(), {error: {code: 'outcome_unknown', message: '没有确认成功，请刷新看一下'}});
    assert.equal(calls.filter((c) => c.method === 'POST').length, 1);
  }
});

test('a write that never arrived (530) is sent to the next machine when it can be', async () => {
  machines['panel-nrt.example.com'] = (call) => (call.path === '/healthz' ? answer('nrt', call) : edgeError(530)());
  const response = await visit('/api/v1/nodes', posted('{"b":2}'));
  assert.equal(await response.text(), 'from lax');
  assert.deepEqual(calls.filter((c) => c.method === 'POST').map((c) => c.body), ['{"b":2}', '{"b":2}']);

  calls = [];
  const stream = new ReadableStream({start(c) { c.enqueue(new TextEncoder().encode('big')); c.close(); }});
  const streamed = await visit('/api/v1/nodes', {method: 'POST', body: stream});
  assert.equal(streamed.status, 504);
  assert.equal(calls.filter((c) => c.method === 'POST').length, 1);
  assert.equal(calls.find((c) => c.method === 'POST').body, 'big');
});

test('a write the panel refused is passed on', async () => {
  machines['panel-nrt.example.com'] = (call) => answer('nrt', call, call.path === '/healthz' ? 204 : 503);
  const response = await visit('/api/v1/nodes', posted('{}'));
  assert.equal(response.status, 503);
  assert.equal(await response.text(), 'from nrt');
});

test('a long connection is passed through as it arrives, without a time limit', async () => {
  mock.timers.enable({apis: ['setTimeout']});
  let feed;
  machines['panel-nrt.example.com'] = () => new Response(
    new ReadableStream({start(controller) { feed = controller; }}),
    {headers: {'X-404-Probe-Node': 'nrt', 'Content-Type': 'text/event-stream'}},
  );
  const response = await visit('/api/v1/agents/stream');
  const reader = response.body.getReader();
  for (const word of ['one', 'two']) {
    mock.timers.tick(60_000);
    feed.enqueue(new TextEncoder().encode(word));
    assert.equal(new TextDecoder().decode((await reader.read()).value), word);
  }
  assert.equal(calls[0].signal.aborted, false);
  feed.close();
});

test('where answers only with the key; internal paths are not public', async () => {
  const known = await visit('/.404-probe/where', {headers: {'X-404-Probe-Worker-Key': KEY}});
  assert.deepEqual(await known.json(), {latitude: '35.6', longitude: '139.7', city: 'Tokyo', country: 'JP', version: 'abc123'});
  for (const [pathname, headers] of [
    ['/.404-probe/where', {}],
    ['/.404-probe/where', {'X-404-Probe-Worker-Key': 'x'.repeat(43)}],
    ['/.404-probe/other', {'X-404-Probe-Worker-Key': KEY}],
    ['//.404-probe/where', {'X-404-Probe-Worker-Key': KEY}],
    ['/%2e404-probe/where', {'X-404-Probe-Worker-Key': KEY}],
    ['/healthz/info', {}],
    ['//healthz/info', {}],
    ['///healthz/info', {}],
    ['/%68ealthz/info', {}],
    ['/healthz/%69nfo', {}],
    ['/healthz%2finfo', {}],
    ['/a/%2e%2e/healthz/info', {}],
    ['/HEALTHZ/info', {}],
    ['/healthz/', {}],
    ['//healthz', {}],
    ['/%ZZ/healthz/info', {}],
  ]) {
    const response = await visit(pathname, {headers});
    assert.equal(response.status, 404, pathname);
  }
  assert.equal(calls.length, 0);
  // Exact /healthz remains reachable for Worker selection self-check.
  const health = await visit('/healthz');
  assert.equal(health.status, 204);
  assert.equal(calls.length, 1);
});

test('a write with empty or non-numeric Content-Length is not buffered for resend', async () => {
  machines['panel-nrt.example.com'] = (call) => (call.path === '/healthz' ? answer('nrt', call) : edgeError(530)());
  for (const badLength of ['', '-1', 'abc']) {
    calls = [];
    const stream = new ReadableStream({start(c) { c.enqueue(new TextEncoder().encode('data')); c.close(); }});
    const response = await visit('/api/v1/nodes', {method: 'POST', body: stream, headers: {'Content-Length': badLength}});
    assert.equal(response.status, 504, `Content-Length=${badLength}`);
    assert.equal(calls.filter((c) => c.method === 'POST').length, 1, `Content-Length=${badLength}`);
  }
});

test('the Worker writes no logs', () => {
  assert.doesNotMatch(fs.readFileSync(workerPath, 'utf8'), /console\./);
});
