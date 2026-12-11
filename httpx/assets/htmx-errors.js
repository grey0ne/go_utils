// Shows the errors of htmx requests, which htmx itself does not swap into the page: the text of a
// text/plain error response (httpx.ErrorPages answers htmx with one), else data-error of the
// element #htmx-error; data-network when the server cannot be reached. The page provides the
// element (its texts in the page's language) and its style; the script has no texts of its own:
//
//   <div id="htmx-error" class="htmx-error" role="alert" hidden data-error="…" data-network="…">
//     <span data-text></span> <button type="button" data-close aria-label="…">×</button></div>
(function () {
  "use strict";
  function box() { return document.getElementById("htmx-error"); }
  function show(text) {
    var el = box();
    if (!el) return;
    var target = el.querySelector("[data-text]") || el;
    target.textContent = text;
    el.hidden = false;
  }
  function hide() {
    var el = box();
    if (el) el.hidden = true;
  }
  document.addEventListener("htmx:responseError", function (e) {
    var xhr = e.detail.xhr, el = box(), text = "";
    if (/^text\/plain/.test(xhr.getResponseHeader("Content-Type") || "")) {
      text = (xhr.responseText || "").trim().slice(0, 500);
    }
    show(text || (el && el.dataset.error) || String(xhr.status));
  });
  function network() {
    var el = box();
    show((el && (el.dataset.network || el.dataset.error)) || "");
  }
  document.addEventListener("htmx:sendError", network);
  document.addEventListener("htmx:timeout", network);
  document.addEventListener("htmx:beforeRequest", hide);
  document.addEventListener("click", function (e) {
    if (e.target instanceof Element && e.target.closest("#htmx-error [data-close]")) hide();
  });
})();
