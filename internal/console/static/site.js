// Shows the fields of the power source that is chosen, on "Create your
// site" and on Settings.
(function () {
  "use strict";
  var group = document.querySelector("[data-site-kind]");
  if (!group) return;
  var show = function () {
    var chosen = group.querySelector("input[name=kind]:checked");
    var kind = chosen ? chosen.value : "solar_battery";
    document.querySelectorAll("[data-kind-fields]").forEach(function (el) {
      el.hidden = el.getAttribute("data-kind-fields") !== kind;
    });
  };
  group.addEventListener("change", show);
  show();
})();
