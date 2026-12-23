'use strict';

const assert = require('node:assert/strict');
const {test} = require('node:test');
const {attach, formatJoinCommand} = require('../web/static/ha-settings.js');

class Element {
  #events = new Map();
  constructor() { this.hidden = true; this.checked = false; this.textContent = ''; }
  setAttribute() {}
  remove() {}
  addEventListener(name, callback) { this.#events.set(name, callback); }
  async emit(name) { await this.#events.get(name)?.(); }
  insertAdjacentElement(_position, child) { this.after = child; }
}

function panel(initial, put, {version, versionResp} = {}) {
  const checkbox = new Element();
  const saved = new Element();
  saved.parentElement = new Element();
  const error = new Element();
  const cmdJoin = new Element();
  const cmdStandbyJoin = new Element();
  const elements = new Map([
    ['ha-auto-failover', checkbox],
    ['ha-auto-saved', saved],
    ['ha-auto-error', error],
    ['ha-cmd-join', cmdJoin],
    ['ha-cmd-standby-join', cmdStandbyJoin],
  ]);
  const docListeners = new Map();
  const doc = {
    getElementById: id => elements.get(id), querySelector: () => null, createElement: () => new Element(),
    addEventListener(name, cb) { docListeners.set(name, cb); },
    removeEventListener(name) { docListeners.delete(name); },
    dispatch(name, detail) { docListeners.get(name)?.({detail}); },
  };
  const win = {setTimeout() { return 1; },clearTimeout() {}, addEventListener() {},removeEventListener() {}};
  let get = initial;
  const widget = attach({
    doc, win, page: () => 'ha', version, session: async () => {},
    request: async (path, method, body) => {
      if (path === '/api/v1/web/version') return versionResp ?? {version: ''};
      return method === 'PUT' ? put(body) : get;
    },
  });
  return {checkbox, saved, error, cmdJoin, cmdStandbyJoin, doc, widget, pending: saved.parentElement.after, setView(view) { get = view; }};
}

test('formatJoinCommand substitutes release tags and falls back for dev versions', () => {
  assert.equal(
    formatJoinCommand('v1.9.0'),
    'curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.9.0/install.sh | sudo PROBE_404_VERSION=v1.9.0 bash -s -- ha join'
  );
  assert.equal(
    formatJoinCommand('v1.9.0-beta.6'),
    'curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.9.0-beta.6/install.sh | sudo PROBE_404_VERSION=v1.9.0-beta.6 bash -s -- ha join'
  );
  assert.equal(
    formatJoinCommand('dev'),
    'curl -fsSL https://github.com/404-git-404/404-probe/releases/download/vX.Y.Z/install.sh | sudo PROBE_404_VERSION=vX.Y.Z bash -s -- ha join'
  );
});

test('both ha join commands track the current Server version', async () => {
  const p = panel({enabled: false}, () => ({}), {versionResp: {version: 'v1.9.0-beta.6'}});
  await new Promise(setImmediate);
  const want = 'curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.9.0-beta.6/install.sh | sudo PROBE_404_VERSION=v1.9.0-beta.6 bash -s -- ha join';
  assert.equal(p.cmdJoin.textContent, want);
  assert.equal(p.cmdStandbyJoin.textContent, want);

  p.doc.dispatch('dashboard:version', 'v1.9.0');
  const upgraded = 'curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.9.0/install.sh | sudo PROBE_404_VERSION=v1.9.0 bash -s -- ha join';
  assert.equal(p.cmdJoin.textContent, upgraded);
  assert.equal(p.cmdStandbyJoin.textContent, upgraded);
  p.widget.close();
});

test('pending saves retain the requested value and clear on confirmed GET', async () => {
  const p = panel({enabled:true,auto_failover:false}, body => ({enabled:true, auto_failover:body.auto_failover, auto_failover_pending:true}));
  await new Promise(setImmediate);
  p.checkbox.checked = true;
  await p.checkbox.emit('change');
  assert.equal(p.checkbox.checked,true);
  assert.equal(p.pending.hidden,false);
  assert.equal(p.pending.textContent,'等待 R2 确认，会自动完成');
  assert.equal(p.saved.hidden,true);
  p.setView({enabled:true,auto_failover:true});
  await p.widget.refresh();
  assert.equal(p.pending.hidden,true);
  assert.equal(p.checkbox.checked,true);
  p.widget.close();
});

test('503 restores the last observed choice and displays the R2 message', async () => {
  const p = panel({enabled:true,auto_failover:false},()=>{throw Object.assign(new Error(), {status:503,details:{message:'现在连不上 R2，暂时不能修改'}})});
  await new Promise(setImmediate);
  p.checkbox.checked=true;
  await p.checkbox.emit('change');
  assert.equal(p.checkbox.checked,false);
  assert.equal(p.pending.hidden,true);
  assert.equal(p.error.textContent,'现在连不上 R2，暂时不能修改');
  p.widget.close();
});

test('the active machine shows why the copy is not kept up to date', async () => {
  const active = new Element();
  active.replaceChildren = (...nodes) => { active.nodes = nodes; };
  const doc = {
    getElementById: id => id === 'ha-active' ? active : null, querySelector: () => null,
    createElement: () => new Element(), addEventListener() {}, removeEventListener() {},
  };
  const win = {setTimeout() { return 1; }, clearTimeout() {}, addEventListener() {}, removeEventListener() {}};
  const view = {enabled: true, active: {node: 'a', problem: '更换底库失败：磁盘空间不足'}};
  const widget = attach({doc, win, page: () => '', version: async () => ({version: ''}), session: async () => {}, request: async () => view});
  widget.render(view);
  assert.deepEqual(active.nodes.filter(n => n.className === 'ha-warn').map(n => n.textContent), [view.active.problem]);
  widget.render({enabled: true, active: {node: 'a'}});
  assert.equal(active.nodes.filter(n => n.className === 'ha-warn').length, 0);
  widget.close();
});
