// The pages' confirmation: a modal dialog (the service design system's .dialog) in place of the
// browser's confirm(), for everything that asks before it acts. No dependencies (htmx optional);
// delegated events, and loaded twice (a page htmx swaps in runs its scripts again, adminx serves
// it too) it still listens once.
//
//   <form method="post" action="/things/1/delete" data-confirm="Delete the thing?">…
//     <button class="button danger">Delete</button></form>
//   <button hx-delete="/things/1" hx-confirm="Delete the thing?">Delete</button>
//
// A form with data-confirm (or adminx's data-adminx-confirm, or an hx-confirm htmx does not send:
// no hx-boost, no hx-post — go_utils' shared forms such as tokenpage's revoke on a page without
// htmx) is sent only after "confirm"; the
// submission then goes on as it would have (htmx, a boosted form, a plain post) with the same
// submit button. htmx's hx-confirm asks the same way. The confirm button is .danger when the
// element, its submit button or the form's first button is .danger, or with data-confirm-danger;
// a dangerous question focuses "cancel". The texts of the buttons: data-confirm-ok and
// data-confirm-cancel, else by the page's language (ru, en, kk). Escape, "cancel" and a click
// on the backdrop decline. Scripts may ask too: window.greyConfirm(message, {danger, ok, cancel})
// → a Promise of true or false.
(function () {
  "use strict";
  if (window.greyConfirm) return;

  var TEXTS = { ru: ["Подтвердить", "Отмена"], en: ["Confirm", "Cancel"], kk: ["Растау", "Бас тарту"] };
  var seq = 0;

  function lang(el) {
    var l = (el && el.closest && el.closest("[lang]")) || document.documentElement;
    return ((l && l.getAttribute("lang")) || "en").slice(0, 2).toLowerCase();
  }

  function ask(message, opts) {
    opts = opts || {};
    var t = TEXTS[opts.lang || lang(opts.from)] || TEXTS.en;
    var opener = document.activeElement;
    var id = "confirm-" + (++seq);
    var d = document.createElement("dialog");
    d.className = "dialog confirm-dialog";
    d.setAttribute("data-confirm-dialog", "");
    d.setAttribute("role", "alertdialog");
    d.setAttribute("aria-describedby", id);
    var p = document.createElement("p");
    p.className = "confirm-message";
    p.id = id;
    p.textContent = message;
    var actions = document.createElement("div");
    actions.className = "form-actions";
    var ok = document.createElement("button");
    ok.type = "button";
    ok.className = opts.danger ? "button danger primary" : "button primary";
    ok.textContent = opts.ok || t[0];
    var cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "button";
    cancel.textContent = opts.cancel || t[1];
    actions.append(ok, cancel);
    d.append(p, actions);
    return new Promise(function (resolve) {
      ok.addEventListener("click", function () { d.close("ok"); });
      cancel.addEventListener("click", function () { d.close("cancel"); });
      d.addEventListener("click", function (e) { // the backdrop: the dialog itself outside its box
        if (e.target !== d) return;
        var r = d.getBoundingClientRect();
        if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) d.close("cancel");
      });
      d.addEventListener("close", function () {
        var yes = d.returnValue === "ok";
        d.remove();
        if (!yes && opener && opener.isConnected && opener.focus) opener.focus();
        resolve(yes);
      });
      document.body.appendChild(d);
      d.returnValue = "";
      d.showModal();
      (opts.danger ? cancel : ok).focus();
    });
  }

  function isDanger(el, submitter) {
    if (!el) return false;
    if (el.hasAttribute("data-confirm-danger")) return true;
    var b = submitter || (el.matches("button, [type=submit]") ? el : el.querySelector("button, [type=submit]"));
    return !!(b && b.classList.contains("danger"));
  }

  function attr(el, name) {
    return (el && el.getAttribute && el.getAttribute(name)) || "";
  }

  window.greyConfirm = ask;

  var ATTRS = ["data-confirm", "data-adminx-confirm", "hx-confirm"];

  // The question of a submitted form: its data-confirm, or an hx-confirm only where htmx does not
  // send the form (htmx asks those itself, through htmx:confirm below).
  function question(form) {
    var m = attr(form, ATTRS[0]) || attr(form, ATTRS[1]);
    if (m) return m;
    m = attr(form, ATTRS[2]);
    if (!m || form.matches("[hx-post], [hx-get], [hx-put], [hx-patch], [hx-delete]")) return "";
    var boost = form.closest("[hx-boost]");
    if (window.htmx && boost && boost.getAttribute("hx-boost") === "true") return "";
    return m;
  }

  // Forms: caught on the way down, before htmx and the page's own listeners; sent again after
  // "confirm" with the question's attributes taken off for that moment, so an older listener of
  // the page (its own data-confirm with confirm()) does not ask a second time.
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!(form instanceof HTMLFormElement)) return;
    var message = question(form);
    if (!message) return;
    if (form.__greyConfirmed) {
      form.__greyConfirmed = false;
      return;
    }
    e.preventDefault();
    e.stopImmediatePropagation();
    var submitter = e.submitter || null;
    ask(message, { danger: isDanger(form, submitter), ok: attr(form, "data-confirm-ok"), cancel: attr(form, "data-confirm-cancel"), from: form })
      .then(function (yes) {
        if (!yes || !form.isConnected) return;
        var saved = ATTRS.map(function (a) { return form.getAttribute(a); });
        ATTRS.forEach(function (a) { form.removeAttribute(a); });
        form.__greyConfirmed = true;
        try {
          if (submitter && submitter.form === form) form.requestSubmit(submitter);
          else form.requestSubmit();
        } finally {
          form.__greyConfirmed = false;
          ATTRS.forEach(function (a, i) { if (saved[i] !== null) form.setAttribute(a, saved[i]); });
        }
      });
  }, true);

  // htmx's hx-confirm.
  document.addEventListener("htmx:confirm", function (e) {
    var q = e.detail && e.detail.question;
    if (!q) return;
    e.preventDefault();
    var el = e.detail.elt;
    ask(q, { danger: isDanger(el), ok: attr(el, "data-confirm-ok"), cancel: attr(el, "data-confirm-cancel"), from: el })
      .then(function (yes) { if (yes) e.detail.issueRequest(true); });
  });
})();
