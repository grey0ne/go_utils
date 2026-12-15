// A combobox whose options come from the server as the user types (WAI-ARIA combobox with a
// listbox popup): for choices too many for a <select>. No dependencies; delegated events, so it
// works on pages htmx swaps in. The page provides the markup (its texts in the page's language)
// and the style; the script has no texts of its own:
//
//   <div class="combobox" data-combobox data-url="/things/options" data-empty="Nothing found">
//     <input type="hidden" name="thing" value="{{.ID}}">          <!-- the value the form sends -->
//     <input type="text" role="combobox" value="{{.Label}}" aria-label="Thing" placeholder="Any">
//     <ul role="listbox" hidden></ul>
//   </div>
//
// The server answers GET data-url?q=<text> with JSON {"options": [{"value", "label", "hint"}]}
// (httpx.WriteOptions); data-url may have its own query. Choosing an option sets the hidden input
// and fires a bubbling "change" on it (an htmx form with hx-trigger="change" reloads); emptying the
// text chooses "" (no value); leaving the field with other text restores the chosen label. The
// text field's own change events stay inside the component. data-delay: the pause before a
// request in ms (default 200). While a request runs the root has the class "is-loading"; the
// active option has aria-selected="true", its hint is a <small>. Every combobox of the page, and of
// the content htmx swaps in, gets its ARIA state (aria-expanded, aria-controls) at once, so the
// markup is valid before the first focus too.
(function () {
  "use strict";
  var seq = 0;

  function parts(el) {
    var root = el && el.closest ? el.closest("[data-combobox]") : null;
    if (!root) return null;
    return {
      root: root,
      value: root.querySelector('input[type="hidden"]'),
      text: root.querySelector('[role="combobox"]'),
      list: root.querySelector('[role="listbox"]'),
    };
  }

  function setup(c) {
    if (c.root.dataset.comboboxReady) return;
    c.root.dataset.comboboxReady = "1";
    if (!c.list.id) c.list.id = "combobox-" + ++seq;
    c.text.setAttribute("aria-controls", c.list.id);
    c.text.setAttribute("aria-autocomplete", "list");
    c.text.setAttribute("aria-expanded", "false");
    c.text.setAttribute("autocomplete", "off");
    c.root.dataset.label = c.text.value;
  }

  function options(c) { return Array.prototype.slice.call(c.list.querySelectorAll('[role="option"]')); }

  function open(c, isOpen) {
    c.list.hidden = !isOpen;
    c.text.setAttribute("aria-expanded", isOpen ? "true" : "false");
    if (!isOpen) {
      c.text.removeAttribute("aria-activedescendant");
      if (c.root._abort) c.root._abort.abort();
      clearTimeout(c.root._timer);
      c.root.classList.remove("is-loading");
    }
  }

  function activate(c, opt) {
    options(c).forEach(function (o) { o.setAttribute("aria-selected", o === opt ? "true" : "false"); });
    if (opt) {
      c.text.setAttribute("aria-activedescendant", opt.id);
      opt.scrollIntoView({ block: "nearest" });
    } else {
      c.text.removeAttribute("aria-activedescendant");
    }
  }

  function choose(c, value, label) {
    c.root.dataset.label = label;
    c.text.value = label;
    open(c, false);
    if (c.value.value === value) return;
    c.value.value = value;
    c.value.dispatchEvent(new Event("change", { bubbles: true }));
  }

  function render(c, items) {
    c.list.textContent = "";
    items.forEach(function (it, i) {
      var li = document.createElement("li");
      li.id = c.list.id + "-" + i;
      li.setAttribute("role", "option");
      li.setAttribute("aria-selected", "false");
      li.dataset.value = it.value == null ? "" : String(it.value);
      li.dataset.label = it.label || "";
      li.appendChild(document.createTextNode(it.label || ""));
      if (it.hint) {
        var hint = document.createElement("small");
        hint.textContent = it.hint;
        li.appendChild(hint);
      }
      c.list.appendChild(li);
    });
    if (!items.length && c.root.dataset.empty) {
      var empty = document.createElement("li");
      empty.className = "combobox-empty";
      empty.setAttribute("aria-disabled", "true");
      empty.textContent = c.root.dataset.empty;
      c.list.appendChild(empty);
    }
    open(c, true);
  }

  // load asks for the options of the typed text (all: of "", on focus: the field shows the chosen
  // label, selected, and the list starts from the top).
  function load(c, all) {
    clearTimeout(c.root._timer);
    var delay = parseInt(c.root.dataset.delay || "200", 10);
    c.root._timer = setTimeout(function () {
      if (c.root._abort) c.root._abort.abort();
      var ctrl = (c.root._abort = new AbortController());
      var url = c.root.dataset.url;
      url += (url.indexOf("?") < 0 ? "?" : "&") + "q=" + encodeURIComponent(all ? "" : c.text.value.trim());
      c.root.classList.add("is-loading");
      fetch(url, { signal: ctrl.signal, headers: { Accept: "application/json" }, credentials: "same-origin" })
        .then(function (r) { if (!r.ok) throw new Error(String(r.status)); return r.json(); })
        .then(function (data) {
          c.root.classList.remove("is-loading");
          if (document.activeElement === c.text) render(c, (data && data.options) || []);
        })
        .catch(function (err) {
          if (err.name !== "AbortError") { c.root.classList.remove("is-loading"); open(c, false); }
        });
    }, delay);
  }

  // Leaving the field: empty text clears the value, other text goes back to the chosen label.
  function settle(c) {
    open(c, false);
    if (c.text.value.trim() === "") {
      if (c.value.value !== "") choose(c, "", "");
      else c.text.value = "";
    } else {
      c.text.value = c.root.dataset.label || "";
    }
  }

  function setupAll(scope) {
    if (!scope || !scope.querySelectorAll) return;
    var roots = Array.prototype.slice.call(scope.querySelectorAll("[data-combobox]"));
    if (scope.matches && scope.matches("[data-combobox]")) roots.push(scope);
    roots.forEach(function (root) {
      var c = parts(root);
      if (c && c.text && c.list) setup(c);
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () { setupAll(document); });
  } else {
    setupAll(document);
  }
  document.addEventListener("htmx:load", function (e) { setupAll(e.target); });

  document.addEventListener("focusin", function (e) {
    var c = parts(e.target);
    if (!c || e.target !== c.text) return;
    setup(c);
    c.text.select();
    load(c, true);
  });

  document.addEventListener("input", function (e) {
    var c = parts(e.target);
    if (!c || e.target !== c.text) return;
    setup(c);
    load(c);
  });

  document.addEventListener("focusout", function (e) {
    var c = parts(e.target);
    if (!c || e.target !== c.text) return;
    settle(c);
  });

  // The text field's own change (on leaving it) is not the component's value: keep it from forms.
  document.addEventListener("change", function (e) {
    var c = parts(e.target);
    if (c && e.target === c.text) e.stopPropagation();
  }, true);

  document.addEventListener("keydown", function (e) {
    var c = parts(e.target);
    if (!c || e.target !== c.text) return;
    setup(c);
    var opts = options(c);
    var current = opts.indexOf(c.list.querySelector('[aria-selected="true"]'));
    switch (e.key) {
      case "ArrowDown":
      case "ArrowUp":
        e.preventDefault();
        if (c.list.hidden) { load(c); return; }
        if (!opts.length) return;
        var next = e.key === "ArrowDown" ? current + 1 : current - 1;
        activate(c, opts[(next + opts.length) % opts.length]);
        break;
      case "Enter":
        if (!c.list.hidden) {
          e.preventDefault(); // never submits the form with a half-typed text
          var opt = opts[current] || (opts.length === 1 ? opts[0] : null);
          if (opt) choose(c, opt.dataset.value, opt.dataset.label);
        }
        break;
      case "Escape":
        if (!c.list.hidden) {
          e.preventDefault();
          open(c, false);
          c.text.value = c.root.dataset.label || "";
        }
        break;
    }
  });

  // mousedown, not click: the text field must not lose the focus (and settle) first.
  document.addEventListener("mousedown", function (e) {
    var opt = e.target instanceof Element ? e.target.closest('[data-combobox] [role="option"]') : null;
    var c = parts(opt);
    if (!c) return;
    e.preventDefault();
    choose(c, opt.dataset.value, opt.dataset.label);
  });

  document.addEventListener("mouseover", function (e) {
    var opt = e.target instanceof Element ? e.target.closest('[data-combobox] [role="option"]') : null;
    var c = parts(opt);
    if (c) activate(c, opt);
  });
})();
