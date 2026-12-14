// adminx: forms with data-confirm ask before they are sent (deleting, the actions).
document.addEventListener("submit", function (event) {
  var msg = event.target.getAttribute && event.target.getAttribute("data-confirm");
  if (msg && !window.confirm(msg)) event.preventDefault();
}, true);
