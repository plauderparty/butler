(function () {
  "use strict";

  function formatDuration(totalSeconds) {
    var seconds = Math.max(Math.floor(totalSeconds), 0);
    var days = Math.floor(seconds / 86400);
    var hours = Math.floor((seconds % 86400) / 3600);
    var minutes = Math.floor((seconds % 3600) / 60);
    if (days > 0) {
      return hours > 0 ? days + "d " + hours + "h" : days + "d";
    }
    if (hours > 0) {
      return minutes > 0 ? hours + "h " + minutes + "m" : hours + "h";
    }
    if (minutes > 0) {
      return minutes + "m";
    }
    return seconds + "s";
  }

  function refresh(root) {
    var nowSeconds = Math.floor(Date.now() / 1000);
    var elements = (root || document).querySelectorAll("time.call-duration[data-since]");
    for (var i = 0; i < elements.length; i++) {
      var element = elements[i];
      var since = Number(element.dataset.since);
      if (!Number.isFinite(since) || since <= 0) {
        continue;
      }
      element.textContent = formatDuration(nowSeconds - since);
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", function () {
      refresh(document);
    });
  } else {
    refresh(document);
  }
  window.setInterval(function () {
    refresh(document);
  }, 15000);
})();
