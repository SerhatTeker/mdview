// Reloads the page when the markdown file is saved, builds the table of
// contents, and draws the mermaid blocks in a theme that matches the light or
// dark color scheme.
//
// The page loads this script at the end of the body, without defer, so the
// table of contents is in place before the first paint. Mermaid is deferred,
// so the blocks are drawn on DOMContentLoaded, once it has run.
(function () {
  "use strict";

  var version = document.body.dataset.version || "";
  var events = new EventSource("/_mdview/events?v=" + encodeURIComponent(version));
  events.addEventListener("reload", function () {
    events.close();
    location.reload();
  });

  toc();
  document.addEventListener("DOMContentLoaded", mermaid);

  // toc lists main's h1-h3 in the nav, nested by level, highlights the section
  // in view, and lets the switch and the t key show and hide it. It starts as
  // the server says (body data-toc, from --no-toc or MDVIEW_TOC), and the
  // choice made on the page holds across reloads in the same tab.
  function toc() {
    var main = document.querySelector("main");
    var list = document.getElementById("toc-list");
    var box = document.getElementById("toc-switch");
    if (!main || !list || !box) {
      return;
    }
    var heads = Array.prototype.slice.call(main.querySelectorAll("h1[id], h2[id], h3[id]"));
    if (heads.length < 2) {
      return;
    }

    var links = [];
    var stack = [{ level: 0, ul: list }];
    heads.forEach(function (h) {
      var level = Number(h.tagName.charAt(1));
      while (stack.length > 1 && stack[stack.length - 1].level >= level) {
        stack.pop();
      }
      var li = document.createElement("li");
      var a = document.createElement("a");
      a.href = "#" + encodeURIComponent(h.id);
      a.textContent = h.textContent;
      li.appendChild(a);
      stack[stack.length - 1].ul.appendChild(li);
      links.push(a);
      var ul = document.createElement("ul");
      li.appendChild(ul);
      stack.push({ level: level, ul: ul });
    });
    list.querySelectorAll("ul:empty").forEach(function (ul) {
      ul.remove();
    });

    var key = "mdview-toc";
    function stored() {
      try {
        return sessionStorage.getItem(key);
      } catch (e) {
        return null;
      }
    }
    function set(on) {
      document.body.classList.toggle("toc-on", on);
      box.checked = on;
      try {
        sessionStorage.setItem(key, on ? "on" : "off");
      } catch (e) {
        // Storage may be off; the toggle still works for this page.
      }
    }

    document.body.classList.add("has-toc");
    var saved = stored();
    set(saved ? saved === "on" : document.body.dataset.toc !== "off");
    box.addEventListener("change", function () {
      set(box.checked);
    });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "t" || e.ctrlKey || e.altKey || e.metaKey || e.repeat || typing(e.target)) {
        return;
      }
      e.preventDefault();
      set(!box.checked);
    });

    // The section in view is the last heading above a line a quarter down the
    // window. At the bottom of the page the last heading on screen wins, as
    // the page cannot scroll it up to that line.
    var active = null;
    function highlight() {
      var line = window.innerHeight / 4;
      var bottom = window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 2;
      var cur = 0;
      heads.forEach(function (h, i) {
        var top = h.getBoundingClientRect().top;
        if (top <= line || (bottom && top < window.innerHeight)) {
          cur = i;
        }
      });
      if (active === links[cur]) {
        return;
      }
      if (active) {
        active.classList.remove("active");
        active.removeAttribute("aria-current");
      }
      active = links[cur];
      active.classList.add("active");
      active.setAttribute("aria-current", "location");
    }
    var queued = false;
    function queue() {
      if (!queued) {
        queued = true;
        window.requestAnimationFrame(function () {
          queued = false;
          highlight();
        });
      }
    }
    window.addEventListener("scroll", queue, { passive: true });
    window.addEventListener("resize", queue);
    window.addEventListener("hashchange", queue);
    window.addEventListener("load", queue);
    highlight();
  }

  // typing tells whether a key press goes into a text field.
  function typing(el) {
    if (!el || !el.tagName) {
      return false;
    }
    if (el.isContentEditable) {
      return true;
    }
    switch (el.tagName) {
      case "TEXTAREA":
      case "SELECT":
        return true;
      case "INPUT":
        return !/^(checkbox|radio|button|submit|reset|range|color|file|image)$/.test(el.type);
    }
    return false;
  }

  function mermaid() {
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
  }
})();
