// New site and the Site page: shows the fields of the site type that is
// chosen, switches off the type a real site cannot be of, and works out
// the line under them as the fields change. A room or a venue has its
// limit worked out of the breaker's numbers as they are typed. A real
// solar site has the box "Inverter and battery": "Check" reads the evcc
// address typed once and shows what answers there. The Site page of a
// real site shows its cap token when "Show" is pressed.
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

  // "simulation" or "live": what is chosen on New site, and on the Site
  // page what the site is.
  var sources = document.querySelector("[data-site-source]");
  var sourceOf = function () {
    if (!sources) return numbers.getAttribute("data-source") || "simulation";
    var chosen = sources.querySelector("input[name=source]:checked");
    return chosen && chosen.value === "live" ? "live" : "simulation";
  };
  // The box "Inverter and battery": whether evcc answers with solar and a
  // battery, and the battery's size in kWh, 0 when evcc gives none.
  var box = document.querySelector("[data-evcc-box]");
  var boxState = function () {
    var inner = box ? box.querySelector("[data-evcc-state]") : null;
    return {
      numbers: !!inner && inner.getAttribute("data-evcc-state") === "connected",
      size: inner ? parseFloat(inner.getAttribute("data-size-kwh")) || 0 : 0
    };
  };
  var fixed = !sources;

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
    var live = sourceOf() === "live";
    var ids = p === "shared" ? ["limit", "peak"] : p === "rack" ? ["rack"] : p === "solar_battery" ? (live ? ["live-inv", "bp"] : ["pv", "inv"]) : [];
    for (var i = 0; i < ids.length; i++) {
      var v = read(ids[i]);
      if (v >= 1000) return { text: "That is " + one(v / 1000) + " MW. These fields are in kW.", warn: true };
    }
    // A real site has no GPU server when it is made: New site says
    // nothing of what its GPUs draw.
    if (!gpus || (!fixed && live)) return { text: "" };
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
    if (live) {
      // A real solar site: the inverter and the battery must each give
      // what the GPUs need at their lowest.
      var liveInv = read("live-inv");
      if (liveInv > 0 && liveInv < low) {
        return { text: "The inverter gives only " + one(liveInv) + " kW. The GPUs need " + one(low) + " kW at their lowest.", error: true };
      }
      var power = read("bp");
      if (power > 0 && power < low) {
        return { text: "The battery gives only " + one(power) + " kW. The GPUs need " + one(low) + " kW at their lowest.", error: true };
      }
      var st = boxState();
      if (!fixed && !st.numbers) return { text: "" };
      var text = function (id) {
        var el = document.getElementById(id);
        return el ? el.value.trim() : "";
      };
      if (!text("until") && !text("ready")) {
        return { text: "No night times. The GPUs use the battery freely until its reserve.", warn: true };
      }
      var size = st.numbers && st.size > 0 ? st.size : read("live-batt");
      var liveReserve = read("live-reserve");
      if (!(size > 0) || !(liveReserve >= 0 && liveReserve < 100) || !(full > 0)) return { text: "" };
      var liveHours = Math.round(size * (1 - liveReserve / 100) / full);
      return { text: draw + " A full battery runs them at full power for about " + liveHours + (liveHours === 1 ? " hour." : " hours.") };
    }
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
    var src = sourceOf();
    var st = boxState();
    document.querySelectorAll("[data-place-fields]").forEach(function (el) {
      var of = el.getAttribute("data-source-fields");
      var off = el.getAttribute("data-place-fields").split(" ").indexOf(p) < 0 || (!!of && of !== src);
      // The battery's size is asked for only when evcc gives none. On the
      // Site page the console decides: a stored size stays shown.
      if (!off && !fixed && el.hasAttribute("data-need-size")) off = !(st.numbers && st.size <= 0);
      el.hidden = off;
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

  // "Check" reads the evcc address typed, once, and the box shows what
  // answers there.
  var checkButton = document.querySelector("[data-evcc-check]");
  var address = document.getElementById("evcc");
  if (box && checkButton && address) {
    checkButton.addEventListener("click", function (event) {
      event.preventDefault();
      checkButton.disabled = true;
      fetch(box.getAttribute("data-src") + "?url=" + encodeURIComponent(address.value.trim()), { credentials: "same-origin", redirect: "manual" })
        .then(function (res) {
          if (!res.ok) { window.location.reload(); return null; }
          return res.text();
        })
        .then(function (html) {
          if (html === null) return;
          box.innerHTML = html;
          show();
        })
        .catch(function () { /* The button can be pressed again. */ })
        .then(function () { checkButton.disabled = false; });
    });
  }

  // The cap token of a real site is hidden until "Show" is pressed.
  var capToken = document.querySelector("[data-cap-token]");
  var capShow = document.querySelector("[data-cap-show]");
  var capFull = document.getElementById("cap-token");
  if (capToken && capShow && capFull) {
    capShow.hidden = false;
    capShow.addEventListener("click", function () {
      var shown = capShow.getAttribute("aria-pressed") === "true";
      capToken.textContent = shown ? capToken.getAttribute("data-masked") : capFull.textContent;
      capShow.setAttribute("aria-pressed", shown ? "false" : "true");
      var label = capShow.querySelector("[data-label]");
      if (label) label.textContent = shown ? "Show" : "Hide";
    });
  }

  // "Simulated or real" on New site: an EV charging site is never a real
  // site, so with "Real site" chosen that type cannot be chosen and its
  // tile says "Simulated sites only". If
  // it was chosen it gives way to the rack.
  var source = function () {
    if (!sources || !group) return;
    var chosen = sources.querySelector("input[name=source]:checked");
    var real = !!chosen && chosen.value === "live";
    group.querySelectorAll("input[name=place]").forEach(function (el) {
      var off = real && ["rack", "room", "venue", "solar_battery"].indexOf(el.value) < 0;
      var tile = el.closest("label");
      if (off && el.checked) {
        var rack = group.querySelector("input[name=place][value=rack]");
        if (rack) rack.checked = true;
      }
      el.disabled = off;
      if (tile) {
        if (off) tile.setAttribute("data-off", "");
        else tile.removeAttribute("data-off");
        var only = tile.querySelector("[data-simulated-only]");
        if (only) only.hidden = !off;
      }
    });
    show();
  };
  if (sources) {
    sources.addEventListener("change", source);
    source();
  }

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
