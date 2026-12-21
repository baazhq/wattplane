// Asks the console for the running replay's state every 2 seconds, and
// puts each part of the answer in its place on the page.
(function () {
  "use strict";
  var page = document.getElementById("running");
  if (!page) return;
  setInterval(function () {
    fetch(page.getAttribute("data-src"), { credentials: "same-origin", redirect: "manual" })
      .then(function (res) {
        // 204: the replay has ended. Anything else that is not the state:
        // without a session the console sends the browser to sign-in.
        if (res.status === 204) { window.location.assign(page.getAttribute("data-after")); return null; }
        if (!res.ok) { window.location.reload(); return null; }
        return res.text();
      })
      .then(function (html) {
        if (html === null) return;
        var fresh = document.createElement("template");
        fresh.innerHTML = html;
        page.querySelectorAll("[data-live]").forEach(function (part) {
          var next = fresh.content.querySelector('[data-live="' + part.getAttribute("data-live") + '"]');
          if (next) part.innerHTML = next.innerHTML;
        });
        document.dispatchEvent(new Event("wattplane:live"));
      })
      .catch(function () { /* The next try is 2 seconds away. */ });
  }, 2000);
})();
