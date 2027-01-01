// The Replay page's "Options": closed when the page opens, unless a
// start failed. Without this script they stay open.
//
// "Fixed cap" holds one limit on every GPU, so with it on "Reclaim power
// from idle GPUs" and "External cap" are switched off and disabled.
// Without this script the server decides: idle GPUs keep their limit, and
// a start with both caps on is refused.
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

  var fixed = panel.querySelector("input[name=fixed]");
  var others = [panel.querySelector("input[name=idle_release]"), panel.querySelector("input[name=budget]")];
  if (!fixed) return;
  // A switch the page itself disabled stays disabled.
  var locked = others.map(function (other) {
    return !other || other.disabled;
  });
  function yieldToFixed() {
    others.forEach(function (other, i) {
      if (!other || locked[i]) return;
      if (fixed.checked) other.checked = false;
      other.disabled = fixed.checked;
    });
  }
  fixed.addEventListener("change", yieldToFixed);
  yieldToFixed();
})();
