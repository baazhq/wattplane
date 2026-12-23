// New site and the Site page: shows the fields of the site type that is
// chosen, and works out the line under them as the fields change. A room
// or a venue has its limit worked out of the breaker's numbers as they
// are typed.
(function () {
  "use strict";
  var numbers = document.querySelector("[data-site-numbers]");
  if (!numbers) return;
  var group = document.querySelector("[data-site-place]");
  // A number as the page writes it, with at most one decimal.
  var one = function (v) {
    return String(Math.round(v * 10) / 10);
  };
  var read = function (id) {
    var el = document.getElementById(id);
    var text = el ? el.value.trim() : "";
    return /^[0-9]*\.?[0-9]+$|^[0-9]+\.$/.test(text) ? parseFloat(text) : NaN;
  };
  var place = function () {
    if (!group) return numbers.getAttribute("data-place") || "";
    var chosen = group.querySelector("input[name=place]:checked");
    return chosen ? chosen.value : "";
  };

  // What a breaker gives in kW, to one decimal as the sum line shows it.
  // NaN while one of its numbers is not in its range.
  var breakerKW = function () {
    var a = read("amps"), v = read("volts"), s = read("share");
    if (!(a > 0 && a <= 1e6 && v > 0 && v <= 1e6 && s >= 1 && s <= 100)) return NaN;
    var three = document.querySelector("input[name=supply]:checked");
    three = three && three.value === "three_phase";
    return Math.round(a * v * s / 100 * (three ? 1.732 : 1) / 100) / 10;
  };

  var line = document.querySelector("[data-site-check]");
  var lineText = document.querySelector("[data-site-check-text]");
  var gpus = parseInt(numbers.getAttribute("data-gpus"), 10) || 0;
  var low = (parseInt(numbers.getAttribute("data-low-mw"), 10) || 0) / 1e6;
  var full = (parseInt(numbers.getAttribute("data-full-mw"), 10) || 0) / 1e6;
  // The same line the console writes when it draws the page.
  var check = function () {
    var p = place();
    var ids = p === "shared" ? ["limit", "peak"] : p === "rack" ? ["rack"] : p === "solar_battery" ? ["pv", "inv"] : [];
    for (var i = 0; i < ids.length; i++) {
      var v = read(ids[i]);
      if (v >= 1000) return { text: "That is " + one(v / 1000) + " MW. These fields are in kW.", warn: true };
    }
    if (!gpus) return { text: "" };
    var draw = gpus + (gpus === 1 ? " GPU" : " GPUs") + " and their servers draw " + one(low) + " to " + one(full) + " kW.";
    if (p === "shared") {
      var limit = read("limit");
      if (!(limit > 0)) return { text: "" };
      var peak = read("peak");
      var left = Math.max(limit - (peak > 0 ? peak : 0), 0);
      if (limit < low) {
        return { text: "The grid connection gives only " + one(limit) + " kW. The GPUs need " + one(low) + " kW at their lowest.", error: true };
      }
      if (left < low) {
        return { text: "At charger peak only " + one(left) + " kW is left. The GPUs need " + one(low) + " kW at their lowest, so the site goes over in those hours.", warn: true };
      }
      if (left >= full) {
        return { text: "Your GPUs draw at most " + one(full) + " kW, so this connection never holds them back.", warn: true };
      }
      return { text: draw + " At charger peak, " + one(left) + " kW is left for them." };
    }
    if (p === "rack" || p === "room" || p === "venue") {
      // One limit, the place's own: the rack's power, or what the
      // breaker's numbers give.
      var source = p === "rack" ? "the rack" : "the breaker";
      var given = p === "rack" ? read("rack") : breakerKW();
      if (!(given > 0)) return { text: "" };
      var Source = source.charAt(0).toUpperCase() + source.slice(1);
      if (given < low) {
        return { text: Source + " gives only " + one(given) + " kW. The GPUs need " + one(low) + " kW at their lowest.", error: true };
      }
      if (given >= full) {
        return { text: "Your GPUs draw at most " + one(full) + " kW, so " + source + " never holds them back.", warn: true };
      }
      return { text: draw + " " + Source + " gives them " + one(given) + " kW." };
    }
    if (p !== "solar_battery") return { text: "" };
    // A solar site's limit is its inverter.
    var inv = read("inv");
    if (inv > 0 && inv < low) {
      return { text: "The inverter gives only " + one(inv) + " kW. The GPUs need " + one(low) + " kW at their lowest.", error: true };
    }
    var batt = read("batt"), reserve = read("reserve");
    if (!(batt > 0) || !(reserve >= 0 && reserve < 100) || !(full > 0)) return { text: "" };
    var hours = Math.round(batt * (1 - reserve / 100) / full);
    return { text: draw + " A full battery runs them at full power for about " + hours + (hours === 1 ? " hour." : " hours.") };
  };
  var show = function () {
    var p = place();
    document.querySelectorAll("[data-place-fields]").forEach(function (el) {
      el.hidden = el.getAttribute("data-place-fields").split(" ").indexOf(p) < 0;
    });
    if (!line || !lineText) return;
    var c = check();
    // The line's three looks: plain with its tick, a warning with a
    // warning mark, an error with an error mark and a field error's
    // colours. The Site page shows the line only when it warns or
    // refuses.
    var look = c.error ? "error" : c.warn ? "warn" : "plain";
    line.hidden = !c.text || (line.hasAttribute("data-warn-only") && look === "plain");
    lineText.textContent = c.text;
    line.setAttribute("data-look", look);
    line.style.background = look === "error" ? "var(--bad-tint)" : look === "warn" ? "var(--warn-tint)" : "var(--good-tint)";
    line.style.color = look === "error" ? "var(--bad)" : look === "warn" ? "var(--warn)" : "var(--text)";
    line.querySelectorAll("[data-site-check-mark]").forEach(function (mark) {
      mark.style.display = mark.getAttribute("data-site-check-mark") === look ? "" : "none";
    });
  };
  if (group) group.addEventListener("change", show);
  numbers.addEventListener("input", show);
  numbers.addEventListener("change", show);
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
  var work = function () {
    var a = read("amps"), v = read("volts"), s = read("share");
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
