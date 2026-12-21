// The visit counters of production (Yandex Metrica, Google Analytics), configured by the data
// attributes of this script's tag (no inline scripts: the CSP). Always asynchronous and started
// only after the page's load event: a counter's host that does not answer (googletagmanager.com
// from some networks hangs until a timeout) then holds neither the load of the page nor its own
// requests (a map's tiles waited ~30 s behind it).
(function () {
  var tag = document.currentScript;
  var ym = tag && tag.dataset.ym, ga = tag && tag.dataset.ga;

  function load(src) {
    var s = document.createElement("script");
    s.async = true;
    s.src = src;
    document.head.appendChild(s);
  }

  function start() {
    if (ym) {
      window.ym = window.ym || function () { (window.ym.a = window.ym.a || []).push(arguments); };
      window.ym.l = Date.now();
      load("https://mc.yandex.ru/metrika/tag.js");
      window.ym(Number(ym), "init", { clickmap: true, trackLinks: true, accurateTrackBounce: true });
    }
    if (ga) {
      window.dataLayer = window.dataLayer || [];
      window.gtag = function () { window.dataLayer.push(arguments); };
      window.gtag("js", new Date());
      window.gtag("config", ga);
      load("https://www.googletagmanager.com/gtag/js?id=" + encodeURIComponent(ga));
    }
  }

  if (document.readyState === "complete") start();
  else window.addEventListener("load", start, { once: true });
})();
