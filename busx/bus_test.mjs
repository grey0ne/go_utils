// Tests of bus.js with a fake WebSocket and fake timers: node --test busx/bus_test.mjs
// (TestBrowserScript runs it from go test when node is installed).
import {test, mock} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('./bus.js', import.meta.url), 'utf8');

class FakeSocket {
  constructor(url) {
    this.url = url;
    this.readyState = 0;
    this.sent = [];
    FakeSocket.all.push(this);
  }
  send(text) { this.sent.push(JSON.parse(text)); }
  close() { this.readyState = 3; }
  // the balancer's side
  open() { this.readyState = 1; this.onopen(); }
  reply(frame) { this.onmessage({data: JSON.stringify(frame)}); }
  drop(code = 1006) { this.readyState = 3; this.onclose({code}); }
  take() { const s = this.sent; this.sent = []; return s; }
}

function load() {
  FakeSocket.all = [];
  const window = {};
  vm.runInNewContext(source, {
    window,
    WebSocket: FakeSocket,
    location: {protocol: 'https:', host: 'example.test'},
    setTimeout: (fn, ms) => setTimeout(fn, ms),
    clearTimeout: (t) => clearTimeout(t),
    Date: {now: () => Date.now()},
    Math, JSON, Map, Set, Array,
  });
  return window.GreyBus;
}

function setup(t) {
  mock.timers.enable({apis: ['setTimeout', 'Date']});
  t.after(() => mock.timers.reset());
  return load();
}

const last = () => FakeSocket.all[FakeSocket.all.length - 1];

test('lazy connect, shared subscription, messages, unsubscribe', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus('/_bus');
  assert.equal(FakeSocket.all.length, 0);
  const got = [];
  let connects = 0;
  bus.onConnect(() => connects++);
  const a = bus.subscribe('money.accounts.42', (d) => got.push(['a', d]));
  const b = bus.subscribe('money.accounts.42', (d) => got.push(['b', d]));
  const ws = last();
  assert.equal(ws.url, 'wss://example.test/_bus');
  ws.open();
  const [sub] = ws.take();
  assert.deepEqual(sub, {type: 'subscribe', channel: 'money.accounts.42', id: sub.id});
  assert.equal(connects, 0, 'onConnect waits for the answers');
  ws.reply({type: 'ack', id: sub.id});
  assert.equal(connects, 1);
  ws.reply({type: 'message', channel: 'money.accounts.42', data: {n: 1}});
  assert.deepEqual(got, [['a', {n: 1}], ['b', {n: 1}]]);
  a.unsubscribe();
  assert.deepEqual(ws.take(), []);
  b.unsubscribe();
  const [unsub] = ws.take();
  assert.equal(unsub.type, 'unsubscribe');
  assert.equal(unsub.channel, 'money.accounts.42');
  ws.reply({type: 'message', channel: 'money.accounts.42', data: 2});
  assert.equal(got.length, 2);
});

test('reconnect with backoff re-subscribes and resyncs', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus('wss://other.test/_bus');
  let connects = 0;
  bus.onConnect(() => connects++);
  bus.subscribe('drawr.game.abc', () => {});
  bus.subscribe('drawr.chat.abc', () => {});
  let ws = last();
  assert.equal(ws.url, 'wss://other.test/_bus');
  ws.open();
  for (const f of ws.take()) ws.reply({type: 'ack', id: f.id});
  assert.equal(connects, 1);

  ws.drop();
  mock.timers.tick(499);
  assert.equal(FakeSocket.all.length, 1, 'no reconnect before half the pause');
  mock.timers.tick(501);
  assert.equal(FakeSocket.all.length, 2);
  ws = last();
  ws.drop(); // failed again: the pause doubles
  mock.timers.tick(999);
  assert.equal(FakeSocket.all.length, 2);
  mock.timers.tick(1001);
  assert.equal(FakeSocket.all.length, 3);
  ws = last();
  ws.open();
  const subs = ws.take();
  assert.deepEqual(subs.map((f) => f.channel).sort(), ['drawr.chat.abc', 'drawr.game.abc']);
  ws.reply({type: 'ack', id: subs[0].id});
  assert.equal(connects, 1);
  ws.reply({type: 'error', id: subs[1].id, channel: subs[1].channel, code: 'unavailable', error: 'x'});
  assert.equal(connects, 2, 'answered, even by an error');

  // a stable connection resets the pause
  mock.timers.tick(60000);
  ws.drop(4000);
  mock.timers.tick(1000);
  assert.equal(FakeSocket.all.length, 4);
});

test('4002 waits the longest pause', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus();
  bus.subscribe('drawr.main_page', () => {});
  last().open();
  last().drop(4002);
  mock.timers.tick(14999);
  assert.equal(FakeSocket.all.length, 1);
  mock.timers.tick(15001);
  assert.equal(FakeSocket.all.length, 2);
});

test('forbidden is final, unavailable is retried', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus();
  const errors = [];
  let ready = 0;
  bus.subscribe('drawr.game.x', () => {}, {onError: (c, m) => errors.push(['x', c, m])});
  bus.subscribe('drawr.game.y', () => {}, {onError: (c) => errors.push(['y', c]), onReady: () => ready++});
  const ws = last();
  ws.open();
  const [x, y] = ws.take();
  ws.reply({type: 'error', id: x.id, channel: x.channel, code: 'forbidden', error: 'no'});
  ws.reply({type: 'error', id: y.id, channel: y.channel, code: 'unavailable', error: 'later'});
  assert.deepEqual(errors, [['x', 'forbidden', 'no'], ['y', 'unavailable']]);
  mock.timers.tick(2000);
  const retried = ws.take();
  assert.deepEqual(retried.map((f) => f.channel), ['drawr.game.y']);
  ws.reply({type: 'ack', id: retried[0].id});
  assert.equal(ready, 1);

  ws.drop();
  mock.timers.tick(1000);
  last().open();
  assert.deepEqual(last().take().map((f) => f.channel), ['drawr.game.y'], 'the refused channel is not re-sent');
});

test('a stale ack after a quick unsubscribe and subscribe', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus();
  let ready = 0;
  const s = bus.subscribe('drawr.chat.k', () => {}, {onReady: () => ready++});
  const ws = last();
  ws.open();
  const [first] = ws.take();
  s.unsubscribe();
  bus.subscribe('drawr.chat.k', () => {}, {onReady: () => ready += 10});
  const [unsub, second] = ws.take();
  assert.equal(unsub.type, 'unsubscribe');
  assert.equal(second.type, 'subscribe');
  ws.reply({type: 'ack', id: first.id});
  assert.equal(ready, 0);
  ws.reply({type: 'ack', id: second.id});
  assert.equal(ready, 10);
});

test('invalid names and close', (t) => {
  const GreyBus = setup(t);
  const bus = new GreyBus();
  const errors = [];
  for (const name of ['', 'Drawr.x', 'a..b', 'a b', 'x'.repeat(201)]) {
    bus.subscribe(name, () => {}, {onError: (c) => errors.push(c)});
  }
  mock.timers.tick(0);
  assert.deepEqual(errors, ['invalid', 'invalid', 'invalid', 'invalid', 'invalid']);
  assert.equal(FakeSocket.all.length, 0);

  bus.subscribe('drawr.main_page', () => {});
  const ws = last();
  ws.open();
  bus.close();
  assert.equal(ws.readyState, 3);
  ws.onclose({code: 1000});
  mock.timers.tick(60000);
  assert.equal(FakeSocket.all.length, 1);
});
