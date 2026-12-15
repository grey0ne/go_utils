// go_utils i18n: the language menu (<details data-lang-menu>) closes on a click outside it and on
// Escape (a <details> alone stays open).
(function () {
  'use strict';
  function menus() { return document.querySelectorAll('details[data-lang-menu][open]'); }
  document.addEventListener('click', function (e) {
    menus().forEach(function (m) { if (!m.contains(e.target)) m.removeAttribute('open'); });
  });
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    menus().forEach(function (m) {
      m.removeAttribute('open');
      var s = m.querySelector('summary');
      if (s && m.contains(document.activeElement)) s.focus();
    });
  });
})();
