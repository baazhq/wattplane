// The Overview's chart: the buttons pick one of its charts, and the
// pointer shows the reading nearest to it.
(function () {
  "use strict";
  var box = document.getElementById("result-charts");
  if (!box) return;
  var points = [];
  try { points = JSON.parse(box.getAttribute("data-points") || "[]"); } catch (e) { points = []; }

  var buttons = box.querySelectorAll("button[data-chart]");
  function show(key) {
    buttons.forEach(function (b) {
      var on = b.getAttribute("data-chart") === key;
      b.setAttribute("aria-pressed", on ? "true" : "false");
      b.style.background = on ? "#1D2532" : "transparent";
      b.style.color = on ? "#FFFFFF" : "#A3ACB9";
      b.style.fontWeight = on ? "500" : "400";
    });
    box.querySelectorAll("[data-panel]").forEach(function (p) { p.hidden = p.getAttribute("data-panel") !== key; });
    box.querySelectorAll("[data-legend]").forEach(function (l) { l.hidden = l.getAttribute("data-legend") !== key; });
  }
  buttons.forEach(function (b) {
    b.addEventListener("click", function () { show(b.getAttribute("data-chart")); });
  });

  // nearest returns the reading whose place along the chart is closest
  // to x, from 0 to 1.
  function nearest(x) {
    var lo = 0, hi = points.length - 1;
    while (hi - lo > 1) {
      var mid = (lo + hi) >> 1;
      if (points[mid].x < x) lo = mid; else hi = mid;
    }
    return Math.abs(points[lo].x - x) <= Math.abs(points[hi].x - x) ? points[lo] : points[hi];
  }

  function row(mark, name, value) {
    var line = document.createElement("div");
    line.style.cssText = "display: flex; align-items: center; gap: 8px";
    line.appendChild(mark);
    line.appendChild(document.createTextNode(name));
    var v = document.createElement("span");
    v.style.cssText = "margin-left: 12px; font-weight: 600";
    v.textContent = value;
    line.appendChild(v);
    return line;
  }

  box.querySelectorAll("[data-panel]").forEach(function (panel) {
    var plot = panel.querySelector("[data-plot]");
    var cursor = plot.querySelector("[data-cursor]");
    var dot = plot.querySelector("[data-dot]");
    var tip = plot.querySelector("[data-tip]");
    var key = panel.getAttribute("data-panel");
    var top = parseFloat(panel.getAttribute("data-top")) || 1;
    var unit = panel.getAttribute("data-unit") || "";

    function hide() { cursor.hidden = true; dot.hidden = true; tip.hidden = true; }
    function move(ev) {
      if (!points.length) return;
      var rect = plot.getBoundingClientRect();
      if (rect.width <= 0) return;
      var p = nearest(Math.min(Math.max((ev.clientX - rect.left) / rect.width, 0), 1));
      var value = p[key];
      var left = p.x * 100, y = (1 - Math.min(value / top, 1)) * 100;
      cursor.style.left = left + "%";
      dot.style.left = left + "%";
      dot.style.top = y + "%";

      tip.textContent = "";
      var when = document.createElement("div");
      when.style.color = "#8690A2";
      when.textContent = p.t;
      tip.appendChild(when);
      var mark = document.createElement("span");
      mark.style.cssText = "width: 8px; height: 8px; border-radius: 50%; background: " + panel.getAttribute("data-colour");
      tip.appendChild(row(mark, panel.getAttribute("data-legend-name"), value + unit));
      if (panel.hasAttribute("data-flat-name")) {
        var dash = document.createElement("span");
        dash.style.cssText = "width: 8px; height: 0; border-top: 2px dashed #8690A2";
        tip.appendChild(row(dash, panel.getAttribute("data-flat-name"), panel.getAttribute("data-flat-value")));
      }
      // The box sits beside the dot, on the side with room for it.
      tip.style.left = ""; tip.style.right = "";
      if (left > 60) tip.style.right = "calc(" + (100 - left) + "% + 14px)"; else tip.style.left = "calc(" + left + "% + 14px)";
      tip.style.top = y > 60 ? "calc(" + y + "% - 90px)" : "calc(" + y + "% + 14px)";
      cursor.hidden = false; dot.hidden = false; tip.hidden = false;
    }
    plot.addEventListener("pointermove", move);
    plot.addEventListener("pointerdown", move);
    plot.addEventListener("pointerleave", hide);
  });
})();
