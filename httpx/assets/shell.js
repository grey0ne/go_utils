// The navigation shell's drawer on narrow screens (httpx.ShellJS, markup in shell.css): the burger
// ([data-shell-toggle]) opens the sidebar over a backdrop, [data-shell-close], Escape, a link in
// the sidebar or a wide window close it. While open the root has data-open, the burger
// aria-expanded="true" and the rest of the page is inert (focus stays in the drawer). Delegated
// events: works on pages htmx swaps in. No texts of its own.
(function () {
  "use strict";
  var wide = window.matchMedia("(min-width: 900px)");

  function shell(el) { return el && el.closest ? el.closest("[data-shell]") : document.querySelector("[data-shell][data-open]"); }

  function outside(root) {
    return Array.prototype.filter.call(root.children, function (el) { return !el.classList.contains("shell-nav"); });
  }

  function setOpen(root, open, restoreFocus) {
    if (!root || root.hasAttribute("data-open") === open) return;
    var burger = root.querySelector("[data-shell-toggle]");
    var nav = root.querySelector(".shell-nav");
    if (open) root.setAttribute("data-open", ""); else root.removeAttribute("data-open");
    if (burger) burger.setAttribute("aria-expanded", open ? "true" : "false");
    outside(root).forEach(function (el) {
      if (el.classList.contains("shell-backdrop")) return; // stays clickable
      if (open) el.setAttribute("inert", ""); else el.removeAttribute("inert");
    });
    if (open && nav) {
      var first = nav.querySelector('[aria-current="page"]') || nav.querySelector("a, button, input, select");
      if (first) first.focus({ preventScroll: true });
    } else if (restoreFocus && burger) {
      burger.focus({ preventScroll: true });
    }
  }

  document.addEventListener("click", function (e) {
    var t = e.target instanceof Element ? e.target : null;
    if (!t) return;
    var toggle = t.closest("[data-shell-toggle]");
    if (toggle) { var r = shell(toggle); setOpen(r, !r.hasAttribute("data-open"), false); return; }
    var close = t.closest("[data-shell-close]");
    if (close) { setOpen(shell(close), false, true); return; }
    var link = t.closest(".shell-nav a[href]");
    if (link) setOpen(shell(link), false, false); // the page changes (or htmx swaps it)
  });

  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var r = document.querySelector("[data-shell][data-open]");
    if (r) { e.preventDefault(); setOpen(r, false, true); }
  });

  function closeAll() {
    Array.prototype.forEach.call(document.querySelectorAll("[data-shell][data-open]"), function (r) { setOpen(r, false, false); });
  }
  if (wide.addEventListener) wide.addEventListener("change", function (e) { if (e.matches) closeAll(); });
  // A page saved in the history (htmx, the back-forward cache) comes back closed.
  document.addEventListener("htmx:beforeHistorySave", closeAll);
  window.addEventListener("pagehide", closeAll);
})();
