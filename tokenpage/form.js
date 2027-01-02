// The new token's form (go_utils tokenpage): a section's box ticks or clears all its operations and
// shows whether some are ticked; the buttons above tick every reading operation, all of them or none.
// They only help to tick: the token gets the operations ticked, one by one. Loaded again by an htmx
// swap, it binds once.
(() => {
  if (window.__tokenpageForm) return;
  window.__tokenpageForm = true;
  const ops = (root) => [...root.querySelectorAll('input[name="op"]')];
  const sync = (form) => {
    for (const group of form.querySelectorAll('.token-group')) {
      const box = group.querySelector('[data-token-group]');
      if (!box) continue;
      const list = ops(group), on = list.filter((o) => o.checked).length;
      box.checked = list.length > 0 && on === list.length;
      box.indeterminate = on > 0 && on < list.length;
    }
  };
  const formOf = (el) => el.closest('form.token-form');
  document.addEventListener('change', (e) => {
    const form = formOf(e.target);
    if (!form) return;
    if (e.target.matches('[data-token-group]')) {
      for (const o of ops(e.target.closest('.token-group'))) o.checked = e.target.checked;
    }
    sync(form);
  });
  document.addEventListener('click', (e) => {
    const button = e.target.closest('[data-token-pick]');
    const form = button && formOf(button);
    if (!form) return;
    const pick = button.dataset.tokenPick;
    for (const o of ops(form)) {
      if (pick === 'read') { if (o.hasAttribute('data-token-read')) o.checked = true; }
      else o.checked = pick === 'all';
    }
    sync(form);
  });
  const start = () => document.querySelectorAll('form.token-form').forEach(sync);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start); else start();
  document.addEventListener('htmx:afterSettle', start);
})();
