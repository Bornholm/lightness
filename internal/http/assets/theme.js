// lightness: the theme of the interface. Loaded in the head, before the
// page paints: the root gets data-theme ("light" or "dark") from the choice
// kept in this browser, else from the system. A click on an element marked
// data-theme-toggle switches and keeps the choice, and one on an element
// marked data-theme-choice keeps "light", "dark" or, with "system", none.
// Each change is announced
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
    var kept = stored() || "system";
    var choices = document.querySelectorAll("[data-theme-choice]");
    for (var j = 0; j < choices.length; j++) {
      choices[j].setAttribute("aria-pressed", String(choices[j].getAttribute("data-theme-choice") === kept));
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
    if (!target || !target.closest) return;
    var choice = target.closest("[data-theme-choice]");
    if (!choice && !target.closest("[data-theme-toggle]")) return;
    var next = choice ? choice.getAttribute("data-theme-choice") : root.dataset.theme === "dark" ? "light" : "dark";
    try {
      if (next === "system") window.localStorage.removeItem(KEY);
      else window.localStorage.setItem(KEY, next);
    } catch (err) {
      // The choice lasts for this page only.
    }
    apply(next === "system" ? (system && system.matches ? "dark" : "light") : next);
    label();
  });

  if (system && system.addEventListener) {
    system.addEventListener("change", function () {
      if (!stored()) apply(system.matches ? "dark" : "light");
    });
  }
  document.addEventListener("DOMContentLoaded", function () {
    label();
    // Without this script the choices do nothing: they stay hidden.
    var choices = document.querySelector("[data-theme-choices]");
    if (choices) choices.hidden = false;
  });
})();
