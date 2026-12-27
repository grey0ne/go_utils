// The pages' modal dialog: a form opened over the page by htmx. No dependencies besides htmx;
// delegated events, so it works on pages htmx swaps in. The page provides one empty dialog (outside
// the parts htmx swaps, or in the body: a navigation brings a new, closed one) and the style; the
// script has no texts of its own:
//
//   <dialog id="dialog" class="dialog" data-dialog aria-labelledby="dialog-title"></dialog>
//
// An opener loads the content into it; its href is the same form as a page of its own (a new
// tab, no htmx), so the server answers both (httpx.InDialog):
//
//   <a class="button" href="/things/1/edit" hx-get="/things/1/edit" hx-target="#dialog">Edit</a>
//
// The content (the server's answer to a request with HX-Target "dialog"):
//
//   <header class="dialog-head"><h2 id="dialog-title">Thing</h2>
//     <button type="button" class="dialog-close" data-dialog-close aria-label="Close">×</button></header>
//   <form class="form" method="post" action="/things/1" hx-post="/things/1" hx-target="#dialog">…
//     <div class="form-actions"><button class="button primary">Save</button>
//       <button type="button" class="button" data-dialog-close>Cancel</button></div></form>
//
// A swap into the dialog opens it (showModal) and focuses the [autofocus] field, else the first
// field of the form. A validation error answers with the content again (the page's htmx config
// must swap that status); success answers with HX-Location (httpx.DialogDone): the page is
// loaded and the dialog closes with it. [data-dialog-close], Escape and a click on the backdrop
// close it — the backdrop only while nothing was typed, so a stray click loses no input. Closing
// empties it.
(function () {
  "use strict";
  // Once per page: shell.js includes this script too (httpx.ShellJS), a page may also load it.
  if (window.greyDialog) return;
  window.greyDialog = true;

  function isDialog(el) {
    return el instanceof HTMLDialogElement && el.hasAttribute("data-dialog");
  }

  function focusFirst(dialog) {
    var f = dialog.querySelector("[autofocus]") ||
      dialog.querySelector("form input:not([type=hidden]):not([disabled]), form select:not([disabled]), form textarea:not([disabled])");
    if (f) f.focus();
  }

  document.addEventListener("htmx:afterSwap", function (e) {
    var d = e.detail && e.detail.target;
    if (!isDialog(d)) return;
    if (!d.firstElementChild) {
      if (d.open) d.close();
      return;
    }
    if (!d.open) d.showModal(); // a form answered again (an error) keeps what was typed: still dirty
    focusFirst(d);
  });

  document.addEventListener("input", function (e) {
    var d = e.target instanceof Element ? e.target.closest("dialog[data-dialog]") : null;
    if (d) d.dataset.dirty = "1";
  });

  document.addEventListener("click", function (e) {
    var t = e.target;
    if (!(t instanceof Element)) return;
    var close = t.closest("[data-dialog-close]");
    if (close) {
      var d = close.closest("dialog[data-dialog]");
      if (d) d.close();
      return;
    }
    if (isDialog(t) && t.open && !t.dataset.dirty) { // the backdrop: the dialog itself outside its box
      var r = t.getBoundingClientRect();
      if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) t.close();
    }
  });

  // "close" does not bubble: caught on the way down.
  document.addEventListener("close", function (e) {
    if (isDialog(e.target)) {
      e.target.replaceChildren();
      delete e.target.dataset.dirty;
    }
  }, true);
})();
