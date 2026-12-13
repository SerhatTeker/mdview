// Reloads the page when the markdown file is saved, and draws the mermaid
// blocks in a theme that matches the light or dark color scheme.
(function () {
  "use strict";

  var version = document.body.dataset.version || "";
  var events = new EventSource("/_mdview/events?v=" + encodeURIComponent(version));
  events.addEventListener("reload", function () {
    events.close();
    location.reload();
  });

  if (!window.mermaid) {
    return;
  }
  var blocks = document.querySelectorAll("pre.mermaid");
  if (blocks.length === 0) {
    return;
  }
  blocks.forEach(function (el) {
    el.dataset.source = el.textContent;
  });

  var dark = window.matchMedia("(prefers-color-scheme: dark)");
  function draw() {
    blocks.forEach(function (el) {
      el.removeAttribute("data-processed");
      el.textContent = el.dataset.source;
    });
    window.mermaid.initialize({
      startOnLoad: false,
      securityLevel: "strict",
      theme: dark.matches ? "dark" : "default",
    });
    window.mermaid.run({ nodes: blocks });
  }
  dark.addEventListener("change", draw);
  draw();
})();
