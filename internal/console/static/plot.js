// The readout of a graph: a hairline that snaps to the nearest reading,
// a dot on each series, and one small card with the time and then every
// series, its value first and its name second. The pointer moves it, and
// so do the arrow keys once the graph has the focus.
(function () {
  "use strict";
  function setUp(plot) {
    if (plot.getAttribute("data-readout-ready")) return;
    var data;
    try { data = JSON.parse(plot.getAttribute("data-readout") || "{}"); } catch (e) { return; }
    var rows = data.rows || [], points = data.points || [];
    if (!points.length) return;
    plot.setAttribute("data-readout-ready", "1");
    var cursor = plot.querySelector("[data-cursor]");
    var dots = plot.querySelector("[data-dots]");
    var tip = plot.querySelector("[data-tip]");
    var at = -1;

    // nearest returns the index of the reading closest to x, from 0 to 1.
    function nearest(x) {
      var lo = 0, hi = points.length - 1;
      while (hi - lo > 1) {
        var mid = (lo + hi) >> 1;
        if (points[mid].x < x) lo = mid; else hi = mid;
      }
      return Math.abs(points[lo].x - x) <= Math.abs(points[hi].x - x) ? lo : hi;
    }
    function hide() { at = -1; cursor.hidden = true; tip.hidden = true; dots.textContent = ""; }
    function show(i) {
      at = i;
      var p = points[i], left = p.x * 100, highest = 100;
      cursor.style.left = left + "%";
      dots.textContent = "";
      tip.textContent = "";
      var when = document.createElement("div");
      when.style.cssText = "color: var(--muted)";
      when.textContent = p.t;
      tip.appendChild(when);
      rows.forEach(function (r, n) {
        var y = p.y ? p.y[n] : null;
        if (y !== null && y !== undefined) {
          var dot = document.createElement("div");
          dot.style.cssText = "position: absolute; width: 9px; height: 9px; margin: -6.5px 0 0 -6.5px; border-radius: 50%; border: 2px solid var(--card); background: " + r.colour + "; left: " + left + "%; top: " + y + "%";
          dots.appendChild(dot);
          highest = Math.min(highest, y);
        }
        var line = document.createElement("div");
        line.style.cssText = "display: grid; grid-template-columns: 14px auto 1fr; align-items: center; gap: 8px";
        var key = document.createElement("span");
        key.style.cssText = "width: 14px; height: 0; border-top: 2px solid " + r.colour;
        var value = document.createElement("span");
        value.style.cssText = "font-weight: 600; color: var(--text); font-variant-numeric: tabular-nums";
        value.textContent = p.v[n];
        var name = document.createElement("span");
        name.style.cssText = "color: var(--text-2)";
        name.textContent = r.name;
        line.appendChild(key); line.appendChild(value); line.appendChild(name);
        tip.appendChild(line);
      });
      // The card sits beside the hairline, on the side with room for it.
      tip.style.left = ""; tip.style.right = "";
      if (left > 60) tip.style.right = "calc(" + (100 - left) + "% + 12px)"; else tip.style.left = "calc(" + left + "% + 12px)";
      tip.style.top = highest > 55 ? "8px" : "calc(" + Math.min(highest + 8, 60) + "% + 8px)";
      cursor.hidden = false; tip.hidden = false;
    }
    function move(ev) {
      var rect = plot.getBoundingClientRect();
      if (rect.width <= 0) return;
      show(nearest(Math.min(Math.max((ev.clientX - rect.left) / rect.width, 0), 1)));
    }
    plot.addEventListener("pointermove", move);
    plot.addEventListener("pointerdown", move);
    plot.addEventListener("pointerleave", function () { if (document.activeElement !== plot) hide(); });
    plot.addEventListener("focus", function () { if (at < 0) show(points.length >> 1); });
    plot.addEventListener("blur", hide);
    plot.addEventListener("keydown", function (ev) {
      var step = ev.key === "ArrowLeft" ? -1 : ev.key === "ArrowRight" ? 1 : 0;
      if (ev.key === "Home") { show(0); ev.preventDefault(); return; }
      if (ev.key === "End") { show(points.length - 1); ev.preventDefault(); return; }
      if (ev.key === "Escape") { hide(); return; }
      if (!step) return;
      ev.preventDefault();
      show(Math.min(Math.max((at < 0 ? points.length >> 1 : at) + step, 0), points.length - 1));
    });
  }
  function all() { document.querySelectorAll("[data-plot][data-readout]").forEach(setUp); }
  all();
  // The Running page swaps its graph for a new one at each reading.
  document.addEventListener("wattplane:live", all);
})();
