const {test} = require('node:test');
const assert = require('node:assert/strict');
const {batchFetcher, coordinator, transportLease} = require('../web/static/network-quality-core.js');
const {fetchJSON} = require('../web/static/agent-state.js');

const path = i => `/api/v1/web/agents/${i.toString(16).padStart(32, '0')}/network-quality/v4/config`;
const paths = request => new URL(request, 'https://example.test').searchParams.getAll('p');

test('shared coordinator starts 40 compatible reads and keeps the regular limit at four', async () => {
  const sent = [];
  const fetcher = batchFetcher(async request => {
    const items = paths(request);
    sent.push(items);
    return new Response(JSON.stringify(items.map(body => ({status: 200, body}))));
  });
  const queue = coordinator({batch: true});
  const owner = {};
  const reads = Array.from({length: 42}, (_, i) => queue.request(i, owner, signal =>
    transportLease(tracked => fetchJSON(path(i), {signal, fetcher: tracked}), fetcher), path(i)));
  assert.equal(queue.snapshot().active, 40);
  assert.equal(queue.snapshot().queued, 2);
  assert.deepEqual(await Promise.all(reads), reads.map((_, i) => path(i)));
  assert.deepEqual(sent.map(items => items.length), [40, 2]);
  await new Promise(setImmediate);
  let finish;
  const regular = new Promise(resolve => { finish = resolve; });
  const other = Array.from({length: 5}, (_, i) => queue.request('detail' + i, owner, () => regular));
  assert.equal(queue.snapshot().active, 4);
  finish();
  await Promise.all(other);
  queue.close();
});

test('per-item failure and cancellation leave the other responses intact', async () => {
  let respond, dispatched, requestSignal;
  const sent = new Promise(resolve => { dispatched = resolve; });
  const fetcher = batchFetcher((request, init) => {
    requestSignal = init.signal;
    dispatched(paths(request));
    return new Promise(resolve => { respond = resolve; });
  });
  const pending = new AbortController(), inflight = new AbortController();
  const skipped = fetchJSON(path(1), {fetcher, signal: pending.signal});
  const cancelled = fetchJSON(path(2), {fetcher, signal: inflight.signal});
  const failed = fetchJSON(path(3), {fetcher});
  const ok = fetchJSON(path(4), {fetcher});
  pending.abort();
  await assert.rejects(skipped, {name: 'AbortError'});
  assert.deepEqual(await sent, [path(2), path(3), path(4)]);
  inflight.abort();
  await assert.rejects(cancelled, {name: 'AbortError'});
  assert.equal(requestSignal.aborted, false);
  respond(new Response(JSON.stringify([
    {status: 200, body: 'unused'},
    {status: 503, body: {error: {code: 'retryable'}}},
    {status: 200, body: {result: 'ok'}},
  ])));
  await assert.rejects(failed, {status: 503});
  assert.deepEqual(await ok, {result: 'ok'});
});

test('the batch transport aborts only when its last item is cancelled', async () => {
  let dispatched;
  const sent = new Promise(resolve => { dispatched = resolve; });
  const fetcher = batchFetcher((_request, {signal}) => {
    dispatched(signal);
    return new Promise((_, reject) => signal.addEventListener('abort', () => reject(signal.reason), {once: true}));
  });
  const a = new AbortController(), b = new AbortController();
  const first = assert.rejects(fetcher(path(1), {signal: a.signal}), {name: 'AbortError'});
  const second = assert.rejects(fetcher(path(2), {signal: b.signal}), {name: 'AbortError'});
  const signal = await sent;
  a.abort();
  assert.equal(signal.aborted, false);
  b.abort();
  assert.equal(signal.aborted, true);
  await Promise.all([first, second]);
});

test('regular reads pass through and a missing batch endpoint has no per-item fallback', async () => {
  const sent = [];
  const fetcher = batchFetcher(async request => {
    sent.push(request);
    return request.startsWith('/api/v1/web/batch?') ? new Response(null, {status: 404}) : new Response('{}');
  });
  await fetchJSON('/api/v1/web/dashboard', {fetcher});
  await assert.rejects(fetchJSON(path(1), {fetcher}), {status: 404});
  assert.equal(sent.length, 2);
  assert.equal(sent[0], '/api/v1/web/dashboard');
  assert.deepEqual(paths(sent[1]), [path(1)]);
});

test('a cancelled read frees its place while the rest of its batch is still on the way', async () => {
  const sent = [], answers = [];
  const fetcher = batchFetcher(request => {
    sent.push(paths(request));
    return new Promise(resolve => answers.push(body => resolve(new Response(JSON.stringify(body)))));
  });
  const queue = coordinator({batch: true});
  const read = (i, owner) => queue.request('card' + i, owner, signal =>
    transportLease(tracked => fetchJSON(path(i), {signal, fetcher: tracked}), fetcher), path(i));
  const gone = {}, stays = {};
  const first = assert.rejects(read(1, gone), {name: 'AbortError'});
  const second = read(2, stays);
  await new Promise(resolve => setTimeout(resolve, 80));
  queue.release(gone);
  const again = read(1, {});
  await new Promise(resolve => setTimeout(resolve, 150));
  assert.deepEqual(sent, [[path(1), path(2)], [path(1)]]);
  answers[1]([{status: 200, body: 'new'}]);
  assert.equal(await again, 'new');
  answers[0]([{status: 200, body: 'old'}, {status: 200, body: 'other'}]);
  assert.equal(await second, 'other');
  await first;
  queue.close();
});

// A timeout has to stay a timeout: an AbortError would skip the backoff and the card's failure text.
test('a read that times out inside a batch still reports a timeout', async () => {
  const fetcher = batchFetcher((_request, {signal}) => new Promise((_, reject) =>
    signal.addEventListener('abort', () => reject(signal.reason), {once: true})));
  await assert.rejects(fetchJSON(path(1), {fetcher, timeoutMs: 100}), {name: 'TimeoutError'});
});

const history = i => `/api/v1/web/agents/${i.toString(16).padStart(32, '0')}/network-quality/v3/history?target_id=${'a'.repeat(32)}&view=1day`;

const resources = i => `/api/v1/web/agents/${i.toString(16).padStart(32, '0')}/resources/history?hours=24`;
const card = i => `/api/v1/web/agents/${i.toString(16).padStart(32, '0')}/network-quality/v5/card?family=ipv4`;
const isHistory = url => url.includes('/history?');

// On a slow link one batch of many histories cannot arrive inside the timeout.
test('each history kind has its own small batches, two in all, and waits before its timeout starts', async () => {
  const sent = [], answers = [];
  const fetcher = batchFetcher(request => {
    const items = paths(request);
    sent.push(items);
    return new Promise(resolve => answers.push(() => resolve(new Response(JSON.stringify(items.map(body => ({status: 200, body})))))));
  });
  const queue = coordinator({batch: true});
  let started = 0;
  const read = url => queue.request(url, {}, signal => {
    started++;
    return transportLease(tracked => fetchJSON(url, {signal, fetcher: tracked}), fetcher);
  }, url);
  const settle = () => new Promise(resolve => setTimeout(resolve, 150));
  const kind = url => url.includes('/resources/') ? 'resources' : url.includes('/v3/history') ? 'latency' : 'small';
  const shape = () => sent.map(items => [items.length, ...new Set(items.map(kind))]);
  const histories = [];
  for (let i = 0; i < 10; i++) {
    if (i < 6) histories.push(read(resources(i)));
    histories.push(read(history(i)));
  }
  const small = [read(path(1)), read(path(2)), read(card(1)), read(card(2))];
  await settle();
  // Settings and card summaries leave at once, in a batch with no history in it.
  assert.deepEqual(shape(), [[4, 'small'], [8, 'latency'], [4, 'resources']]);
  assert.equal(started, 16);
  assert.equal(queue.snapshot().queued, 4);
  answers[1]();
  await settle();
  assert.deepEqual(shape().slice(3), [[2, 'resources']]);
  for (let i = 0; i < answers.length; i++) { answers[i](); await settle(); }
  assert.deepEqual(shape().slice(4), [[2, 'latency']]);
  assert.equal((await Promise.all([...histories, ...small])).length, 20);
  queue.close();
});

test('a half-cancelled history batch still counts as one of the two', async () => {
  const sent = [];
  const fetcher = batchFetcher(request => { sent.push(paths(request)); return new Promise(() => {}); });
  const queue = coordinator({batch: true});
  const owners = Array.from({length: 24}, () => ({}));
  const reads = owners.map((owner, i) => queue.request(i, owner, signal =>
    transportLease(tracked => fetchJSON(history(i), {signal, fetcher: tracked}), fetcher), history(i)).catch(error => error.name));
  await new Promise(resolve => setTimeout(resolve, 100));
  assert.deepEqual(sent.map(items => items.length), [8, 8]);
  for (const owner of owners.slice(0, 4)) queue.release(owner);
  await new Promise(resolve => setTimeout(resolve, 100));
  assert.equal(sent.length, 2);
  // A whole batch given up frees its place.
  for (const owner of owners.slice(4, 8)) queue.release(owner);
  await new Promise(resolve => setTimeout(resolve, 100));
  assert.deepEqual(sent.map(items => items.length), [8, 8, 8]);
  queue.close();
  await Promise.all(reads);
});
