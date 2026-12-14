// adminx: forms with data-adminx-confirm (not data-confirm: the projects ask for those themselves) ask before they are sent (deleting, the actions).
document.addEventListener("submit", function (event) {
  var msg = event.target.getAttribute && event.target.getAttribute("data-adminx-confirm");
  if (msg && !window.confirm(msg)) event.preventDefault();
}, true);
