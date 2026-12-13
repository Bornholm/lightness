// lightness: the theme of the interface. Loaded in the head, before the
// page paints: the root gets data-theme ("light" or "dark") from the choice
// kept in this browser, else from the system. A click on an element marked
// data-theme-toggle switches and keeps the choice. Each change is announced
// by a "lightness:theme" event on the document.
(function () {
  "use strict";
  var KEY = "lightness-theme";
  var root = document.documentElement;
  var system = window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;

  function stored() {
    try {
      var value = window.localStorage.getItem(KEY);
      return value === "light" || value === "dark" ? value : null;
    } catch (err) {
      return null;
    }
  }

  function label() {
    var text = root.dataset.theme === "dark" ? "Passer au thème clair" : "Passer au thème sombre";
    var toggles = document.querySelectorAll("[data-theme-toggle]");
    for (var i = 0; i < toggles.length; i++) {
      toggles[i].setAttribute("aria-label", text);
      toggles[i].setAttribute("title", text);
    }
  }

  function apply(theme) {
    if (root.dataset.theme === theme) return;
    root.dataset.theme = theme;
    label();
    document.dispatchEvent(new CustomEvent("lightness:theme", { detail: theme }));
  }

  root.dataset.theme = stored() || (system && system.matches ? "dark" : "light");

  document.addEventListener("click", function (event) {
    var target = event.target;
    if (!target || !target.closest || !target.closest("[data-theme-toggle]")) return;
    var next = root.dataset.theme === "dark" ? "light" : "dark";
    try {
      window.localStorage.setItem(KEY, next);
    } catch (err) {
      // The choice lasts for this page only.
    }
    apply(next);
  });

  if (system && system.addEventListener) {
    system.addEventListener("change", function () {
      if (!stored()) apply(system.matches ? "dark" : "light");
    });
  }
  document.addEventListener("DOMContentLoaded", label);
})();
