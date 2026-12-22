'use strict';

const assert = require('node:assert/strict');
const {test} = require('node:test');
const {attach} = require('../web/static/ha-settings.js');

class Element {
  #events = new Map();
  constructor() { this.hidden = true; this.checked = false; }
  setAttribute() {}
  remove() {}
  addEventListener(name, callback) { this.#events.set(name, callback); }
  async emit(name) { await this.#events.get(name)?.(); }
  insertAdjacentElement(_position, child) { this.after = child; }
}

function panel(initial, put) {
  const checkbox = new Element();
  const saved = new Element();
  saved.parentElement = new Element();
  const error = new Element();
  const elements = new Map([['ha-auto-failover',checkbox], ['ha-auto-saved',saved], ['ha-auto-error',error]]);
  const doc = {
    getElementById: id => elements.get(id), querySelector: () => null, createElement: () => new Element(),
    addEventListener() {}, removeEventListener() {},
  };
  const win = {setTimeout() { return 1; },clearTimeout() {}, addEventListener() {},removeEventListener() {}};
  let get = initial;
  const widget = attach({doc,win,page:()=> 'ha', session:async()=>{},request:async(_path,method,body) => method === 'PUT' ? put(body) : get});
  return {checkbox,saved,error,widget,pending:saved.parentElement.after, setView(view) { get=view; }};
}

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
