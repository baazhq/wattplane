// The Compare page's two lists name each replay with the time it was
// started. The page carries that time in UTC; this writes it in the
// browser's own time.
(function () {
  "use strict";
  var months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  function two(n) {
    return (n < 10 ? "0" : "") + n;
  }
  var options = document.querySelectorAll("option[data-started]");
  for (var i = 0; i < options.length; i++) {
    var option = options[i];
    var at = new Date(option.getAttribute("data-started"));
    if (isNaN(at.getTime())) {
      continue;
    }
    var local = at.getDate() + " " + months[at.getMonth()] + " " + two(at.getHours()) + ":" + two(at.getMinutes());
    option.textContent = option.textContent.replace(option.getAttribute("data-started-text"), local);
  }
})();
