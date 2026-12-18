// Shows the fields of the place that is chosen, on "Create your site"
// and on Settings, and for a room or a venue works the limit out of the
// breaker's numbers as they are typed.
(function () {
  "use strict";
  var group = document.querySelector("[data-site-place]");
  if (!group) return;
  var show = function () {
    var chosen = group.querySelector("input[name=place]:checked");
    var place = chosen ? chosen.value : "solar_battery";
    document.querySelectorAll("[data-place-fields]").forEach(function (el) {
      el.hidden = el.getAttribute("data-place-fields").split(" ").indexOf(place) < 0;
    });
  };
  group.addEventListener("change", show);
  show();

  var sum = document.querySelector("[data-breaker-sum]");
  var amps = document.getElementById("amps");
  var volts = document.getElementById("volts");
  var share = document.getElementById("share");
  if (!sum || !amps || !volts || !share) return;
  // A number as the page writes it: at most three decimals, no zeros at
  // the end.
  var plain = function (v) {
    return String(Math.round(v * 1000) / 1000);
  };
  var read = function (el) {
    var text = el.value.trim();
    return /^[0-9]*\.?[0-9]+$|^[0-9]+\.$/.test(text) ? parseFloat(text) : NaN;
  };
  var work = function () {
    var a = read(amps), v = read(volts), s = read(share);
    if (!(a > 0 && a <= 1e6 && v > 0 && v <= 1e6 && s >= 1 && s <= 100)) {
      sum.textContent = "";
      return;
    }
    var three = document.querySelector("input[name=supply]:checked");
    three = three && three.value === "three_phase";
    var watts = a * v * s / 100 * (three ? 1.732 : 1);
    var kw = plain(Math.round(watts / 100) / 10);
    sum.textContent = (three
      ? "1.732 × " + plain(v) + " V × " + plain(a) + " A × "
      : plain(a) + " A × " + plain(v) + " V × ") + plain(s) + "% = " + kw + " kW for your GPUs and servers";
  };
  [amps, volts, share].forEach(function (el) { el.addEventListener("input", work); });
  document.querySelectorAll("input[name=supply]").forEach(function (el) { el.addEventListener("change", work); });
  work();
})();
