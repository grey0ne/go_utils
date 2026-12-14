// CONFIG (above): cache, scope, immutable and bypass path prefixes, lang, offline pages by language.
// - Immutable prefixes: cache first (their URLs change with their content).
// - Navigations: always the network (a deploy is seen at once); offline, the page of the path's language.
// - Anything else (the API, sign-in, the bus) is not touched.

function under(pathname, prefixes) {
  return prefixes.some(function (p) {
    return pathname === p.replace(/\/$/, "") || pathname.indexOf(p) === 0;
  });
}

self.addEventListener("install", function () {
  self.skipWaiting();
});

self.addEventListener("activate", function (event) {
  event.waitUntil(
    caches.keys().then(function (keys) {
      return Promise.all(keys.filter(function (k) { return k.indexOf("pwa-") === 0 && k !== CONFIG.cache; })
        .map(function (k) { return caches.delete(k); }));
    }).then(function () { return self.clients.claim(); })
  );
});

function offline(pathname) {
  var m = /^\/([a-z]{2,3})(\/|$)/.exec(pathname);
  var page = (m && CONFIG.offline[m[1]]) || CONFIG.offline[CONFIG.lang];
  return new Response(page, { status: 503, headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" } });
}

self.addEventListener("fetch", function (event) {
  var request = event.request;
  if (request.method !== "GET") return;
  var url = new URL(request.url);
  if (url.origin !== self.location.origin || under(url.pathname, CONFIG.bypass)) return;

  if (under(url.pathname, CONFIG.immutable)) {
    event.respondWith(caches.open(CONFIG.cache).then(function (cache) {
      return cache.match(request).then(function (cached) {
        return cached || fetch(request).then(function (response) {
          if (response.ok) cache.put(request, response.clone());
          return response;
        });
      });
    }));
    return;
  }

  if (request.mode === "navigate" && url.pathname.indexOf(CONFIG.scope) === 0) {
    event.respondWith(fetch(request).catch(function () { return offline(url.pathname); }));
  }
});
