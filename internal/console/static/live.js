// Reloads the part of a page marked id="live" every 5 seconds, from the
// address in its data-src: the numbers of the GPUs page, the servers of
// "Add your GPU servers".
(function () {
  "use strict";
  var live = document.getElementById("live");
  if (!live) return;
  setInterval(function () {
    fetch(live.getAttribute("data-src"), { credentials: "same-origin", redirect: "manual" })
      .then(function (res) {
        // Without a session the console sends the browser to sign-in.
        if (!res.ok) { window.location.reload(); return null; }
        return res.text();
      })
      .then(function (html) { if (html !== null) live.innerHTML = html; })
      .catch(function () { /* The next try is 5 seconds away. */ });
  }, 5000);
})();
