// Shows a day as soon as it is chosen from the list.
(function () {
  "use strict";
  var form = document.getElementById("choose");
  if (!form) return;
  form.addEventListener("change", function (event) {
    if (event.target && event.target.name === "day") form.submit();
  });
})();
