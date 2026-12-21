// The Results page's graph: the buttons pick one of its graphs.
(function () {
  "use strict";
  var box = document.getElementById("result-charts");
  if (!box) return;
  var buttons = box.querySelectorAll("button[data-chart]");
  function show(key) {
    buttons.forEach(function (b) {
      b.setAttribute("aria-pressed", b.getAttribute("data-chart") === key ? "true" : "false");
    });
    box.querySelectorAll("[data-panel]").forEach(function (p) { p.hidden = p.getAttribute("data-panel") !== key; });
  }
  buttons.forEach(function (b) {
    b.addEventListener("click", function () { show(b.getAttribute("data-chart")); });
  });
})();
