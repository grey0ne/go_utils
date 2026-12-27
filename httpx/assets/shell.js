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
    if (document.querySelector("dialog[open]")) return; // a dialog closes first (natively)
    var r = document.querySelector("[data-shell][data-open]");
    if (r) { e.preventDefault(); setOpen(r, false, true); }
  });

  // A dialog written in the sidebar (the feedback button's: go_utils feedbackx) moves to the end
  // of the body: the closed drawer hides what it holds and the open one makes the rest inert.
  function portal() {
    Array.prototype.forEach.call(document.querySelectorAll(".shell-nav dialog"), function (d) { document.body.appendChild(d); });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", portal); else portal();
  document.addEventListener("htmx:afterSettle", portal);

  function closeAll() {
    Array.prototype.forEach.call(document.querySelectorAll("[data-shell][data-open]"), function (r) { setOpen(r, false, false); });
  }
  if (wide.addEventListener) wide.addEventListener("change", function (e) { if (e.matches) closeAll(); });
  // Services: [data-shell-apps] opens the dialog #shell-apps (Escape and its form
  // method="dialog" close it natively); a click outside its box closes it too.
  document.addEventListener("click", function (e) {
    var t = e.target instanceof Element ? e.target : null;
    if (!t) return;
    var dialog = document.getElementById("shell-apps");
    if (!dialog || typeof dialog.showModal !== "function") return;
    if (t.closest("[data-shell-apps]")) { if (!dialog.open) dialog.showModal(); return; } // icons load lazily: only now
    if (t === dialog) { // the backdrop: the dialog itself outside its content box
      var r = dialog.getBoundingClientRect();
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) dialog.close();
    }
  });
  // A project's icon that does not load becomes its name's first letter.
  function broken(img) {
    var tile = img.closest(".shell-app");
    var name = tile ? tile.textContent.trim() : "";
    var letter = document.createElement("span");
    letter.className = "shell-app-letter";
    letter.setAttribute("aria-hidden", "true");
    letter.textContent = name ? name.charAt(0).toUpperCase() : "·";
    img.replaceWith(letter);
  }
  document.addEventListener("error", function (e) {
    if (e.target instanceof HTMLImageElement && e.target.classList.contains("shell-app-icon")) broken(e.target);
  }, true);

  // A form's hx-confirm asks before it is sent also where htmx does not send it (no hx-boost, no
  // hx-post): the confirmation of go_utils' shared forms (tokenpage's revoke) in every project.
  document.addEventListener("submit", function (e) {
    var form = e.target, msg = form.getAttribute && form.getAttribute("hx-confirm");
    if (!msg || form.matches("[hx-post], [hx-get], [hx-put], [hx-patch], [hx-delete]")) return;
    var boost = form.closest("[hx-boost]");
    if (window.htmx && boost && boost.getAttribute("hx-boost") === "true") return; // htmx asks
    if (window.greyConfirm) return; // httpx.Confirm (confirm.js) asks in its dialog
    if (!window.confirm(msg)) { e.preventDefault(); e.stopImmediatePropagation(); }
  }, true);

  // A page saved in the history (htmx, the back-forward cache) comes back closed.
  function closeApps() { var d = document.getElementById("shell-apps"); if (d && d.open) d.close(); }
  document.addEventListener("htmx:beforeHistorySave", function () { closeAll(); closeApps(); });
  window.addEventListener("pagehide", closeAll);
})();
