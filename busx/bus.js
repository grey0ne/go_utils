// GreyBus: a page's subscriptions to the message bus of the shared balancer (go_utils busx,
// deploy.json bus.browser). Served by busx.BrowserScript; a plain script tag, no dependencies.
//
//   const bus = new GreyBus('/_bus');   // a path on the page's host, or a ws:// / wss:// URL
//   const sub = bus.subscribe('money.accounts.42', data => { … }, {
//     onError: (code, message) => { … },  // forbidden | invalid | limit: final; unavailable: retried
//     onReady: () => { … },               // the subscription is active (after every (re)subscribe)
//   });
//   sub.unsubscribe();
//   bus.onConnect(() => { … });  // after every (re)connect, once every subscription is answered
//   bus.close();
//
// It connects on the first subscribe and reconnects after a pause (1 s doubling to 30 s, with
// jitter; back to 1 s after a minute connected), subscribing every channel again. Several
// subscribers of one channel share one subscription of the balancer. Delivery is at most once and
// nothing is stored: resync what the page shows in onConnect (re-fetch it over HTTP). A channel
// refused with forbidden, invalid or limit is dropped (subscribe again to retry, e.g. after a
// sign-in); one refused with unavailable is tried again later.
(function () {
  'use strict';

  var CHANNEL = /^[a-z0-9_-]+(\.[a-z0-9_-]+)*$/;
  var MIN_DELAY = 1000;
  var MAX_DELAY = 30000;
  var STABLE = 60000; // connected this long: the next failure starts from MIN_DELAY again

  function GreyBus(url) {
    this.url = url || '/_bus';
    this.channels = new Map(); // name → {subs: Set, retry, retryDelay}
    this.pending = new Map(); // id → {type, channel, entry, initial}
    this.callbacks = [];
    this.ws = null;
    this.nextId = 1;
    this.delay = MIN_DELAY;
    this.timer = null;
    this.openedAt = null; // Date.now() of the open connection
    this.waiting = 0; // initial subscribes of this connection not answered yet
    this.closed = false;
  }

  GreyBus.prototype.subscribe = function (channel, handler, options) {
    options = options || {};
    var sub = {
      handler: handler,
      onError: options.onError,
      onReady: options.onReady,
      unsubscribe: function () {},
    };
    if (this.closed || typeof channel !== 'string' || channel.length > 200 || !CHANNEL.test(channel)) {
      setTimeout(function () { call(sub.onError, 'invalid', 'invalid channel name'); }, 0);
      return sub;
    }
    var self = this;
    var entry = this.channels.get(channel);
    if (!entry) {
      entry = {subs: new Set(), retry: null, retryDelay: 0};
      this.channels.set(channel, entry);
      if (this.isOpen()) this.sendSubscribe(channel, entry, false);
      else this.connect();
    }
    entry.subs.add(sub);
    sub.unsubscribe = function () { self.drop(channel, sub); };
    return sub;
  };

  GreyBus.prototype.onConnect = function (fn) {
    this.callbacks.push(fn);
  };

  GreyBus.prototype.close = function () {
    this.closed = true;
    clearTimeout(this.timer);
    this.channels.forEach(function (entry) { clearTimeout(entry.retry); });
    this.channels.clear();
    this.pending.clear();
    if (this.ws) this.ws.close(1000);
    this.ws = null;
  };

  GreyBus.prototype.isOpen = function () {
    return this.ws !== null && this.ws.readyState === 1;
  };

  GreyBus.prototype.drop = function (channel, sub) {
    var entry = this.channels.get(channel);
    if (!entry || !entry.subs.delete(sub) || entry.subs.size > 0) return;
    this.channels.delete(channel);
    clearTimeout(entry.retry);
    if (this.isOpen()) this.send('unsubscribe', channel, null, false);
  };

  GreyBus.prototype.send = function (type, channel, entry, initial) {
    var id = this.nextId++;
    this.pending.set(id, {type: type, channel: channel, entry: entry, initial: initial});
    this.ws.send(JSON.stringify({type: type, channel: channel, id: id}));
  };

  GreyBus.prototype.sendSubscribe = function (channel, entry, initial) {
    clearTimeout(entry.retry);
    entry.retry = null;
    this.send('subscribe', channel, entry, initial);
  };

  GreyBus.prototype.connect = function () {
    if (this.closed || this.ws || this.timer) return;
    var url = this.url;
    if (!/^wss?:\/\//.test(url)) {
      url = (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + url;
    }
    var ws = new WebSocket(url);
    var self = this;
    this.ws = ws;
    ws.onopen = function () { self.opened(); };
    ws.onmessage = function (ev) { self.receive(ev.data); };
    ws.onclose = function (ev) { if (self.ws === ws) self.disconnected(ev.code); };
    ws.onerror = function () {}; // a close follows
  };

  GreyBus.prototype.opened = function () {
    this.openedAt = Date.now();
    this.waiting = 0;
    var self = this;
    this.channels.forEach(function (entry, channel) {
      self.waiting++;
      self.sendSubscribe(channel, entry, true);
    });
    if (this.waiting === 0) this.connected();
  };

  // connected runs the callbacks once the subscriptions of the connection are answered: a resync
  // there sees every change published after them.
  GreyBus.prototype.connected = function () {
    this.callbacks.slice().forEach(function (fn) { call(fn); });
  };

  GreyBus.prototype.disconnected = function (code) {
    this.ws = null;
    this.pending.clear();
    if (this.closed) return;
    this.channels.forEach(function (entry) {
      clearTimeout(entry.retry);
      entry.retry = null;
    });
    if (this.openedAt !== null && Date.now() - this.openedAt >= STABLE) this.delay = MIN_DELAY;
    this.openedAt = null;
    // 4000: too slow, 4001: the route changed (a reload) — reconnect as after any failure.
    // 4002: a protocol violation would repeat at once: wait the longest pause.
    if (code === 4002) this.delay = MAX_DELAY;
    if (this.channels.size === 0) return; // connect again on the next subscribe
    var wait = this.delay / 2 + Math.random() * this.delay / 2;
    this.delay = Math.min(this.delay * 2, MAX_DELAY);
    var self = this;
    this.timer = setTimeout(function () {
      self.timer = null;
      self.connect();
    }, wait);
  };

  GreyBus.prototype.receive = function (text) {
    var f;
    try {
      f = JSON.parse(text);
    } catch (e) {
      return;
    }
    if (f.type === 'message') {
      var entry = this.channels.get(f.channel);
      if (!entry) return;
      Array.from(entry.subs).forEach(function (sub) { call(sub.handler, f.data); });
      return;
    }
    if (f.type !== 'ack' && f.type !== 'error') return;
    var p = this.pending.get(f.id);
    if (!p) return;
    this.pending.delete(f.id);
    if (p.type === 'subscribe') this.answered(p, f);
    if (p.initial && --this.waiting === 0) this.connected();
  };

  // answered handles the reply to a subscribe, unless the channel was unsubscribed meanwhile.
  GreyBus.prototype.answered = function (p, f) {
    var entry = p.entry;
    if (this.channels.get(p.channel) !== entry) return;
    var subs = Array.from(entry.subs);
    if (f.type === 'ack') {
      entry.retryDelay = 0;
      subs.forEach(function (sub) { call(sub.onReady); });
      return;
    }
    if (f.code === 'unavailable') {
      entry.retryDelay = Math.min((entry.retryDelay || MIN_DELAY) * 2, MAX_DELAY);
      var self = this;
      entry.retry = setTimeout(function () {
        entry.retry = null;
        if (self.channels.get(p.channel) === entry && self.isOpen()) self.sendSubscribe(p.channel, entry, false);
      }, entry.retryDelay / 2 + Math.random() * entry.retryDelay / 2);
    } else {
      this.channels.delete(p.channel); // forbidden, invalid, limit: final
    }
    subs.forEach(function (sub) { call(sub.onError, f.code, f.error); });
  };

  function call(fn) {
    if (typeof fn !== 'function') return;
    try {
      fn.apply(null, Array.prototype.slice.call(arguments, 1));
    } catch (e) {
      setTimeout(function () { throw e; }, 0); // reported, without stopping the others
    }
  }

  window.GreyBus = GreyBus;
})();
