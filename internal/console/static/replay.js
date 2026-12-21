// The Replay page's "Options": closed when the page opens, unless a
// start failed. Without this script they stay open.
(function () {
  "use strict";
  var button = document.querySelector("[data-options-button]");
  var panel = document.querySelector("[data-options]");
  if (!button || !panel) return;
  function show(open) {
    panel.hidden = !open;
    button.setAttribute("aria-expanded", open ? "true" : "false");
  }
  show(panel.hasAttribute("data-open"));
  button.addEventListener("click", function () {
    show(panel.hidden);
  });
})();
