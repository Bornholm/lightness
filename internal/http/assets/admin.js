// lightness: the « Aller à » dialog of the administration. Ctrl K, or a
// click on the field of the sidebar, opens it. Typing filters the
// destinations, the arrows move between them, Enter opens the one chosen.
// Without this script the side navigation still leads everywhere.
(function () {
  "use strict";
  // The entry of the page shown may be under the edge of the sidebar.
  var current = document.querySelector('.sidebar [aria-current="page"]');
  if (current) current.scrollIntoView({ block: "nearest" });

  var dialog = document.getElementById("goto");
  var openers = Array.prototype.slice.call(document.querySelectorAll("[data-goto-open]"));
  if (!dialog || !openers.length || typeof dialog.showModal !== "function") return;

  var input = dialog.querySelector("[data-goto-input]");
  var empty = dialog.querySelector("[data-goto-empty]");
  var options = Array.prototype.slice.call(dialog.querySelectorAll("[data-goto-url]"));
  var active = -1;

  options.forEach(function (option, i) {
    option.id = "goto-" + i;
  });

  function fold(text) {
    return text.normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();
  }

  function visible() {
    return options.filter(function (option) {
      return !option.hidden;
    });
  }

  function choose(index) {
    var shown = visible();
    options.forEach(function (option) {
      option.setAttribute("aria-selected", "false");
    });
    active = shown.length ? (index + shown.length) % shown.length : -1;
    if (active < 0) {
      input.removeAttribute("aria-activedescendant");
      return;
    }
    shown[active].setAttribute("aria-selected", "true");
    input.setAttribute("aria-activedescendant", shown[active].id);
    shown[active].scrollIntoView({ block: "nearest" });
  }

  function filter() {
    var words = fold(input.value).split(/\s+/).filter(Boolean);
    options.forEach(function (option) {
      var text = fold(option.textContent);
      option.hidden = !words.every(function (word) {
        return text.indexOf(word) >= 0;
      });
    });
    empty.hidden = visible().length > 0;
    choose(0);
  }

  function open() {
    input.value = "";
    filter();
    dialog.showModal();
    input.focus();
  }

  function go(option) {
    if (option) window.location.href = option.getAttribute("data-goto-url");
  }

  openers.forEach(function (opener) {
    opener.hidden = false;
    opener.addEventListener("click", open);
  });

  document.addEventListener("keydown", function (event) {
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === "k") {
      event.preventDefault();
      if (dialog.open) dialog.close();
      else open();
    }
  });

  input.addEventListener("input", filter);
  input.addEventListener("keydown", function (event) {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      choose(active + (event.key === "ArrowDown" ? 1 : -1));
    } else if (event.key === "Enter") {
      event.preventDefault();
      go(visible()[active]);
    }
  });

  options.forEach(function (option) {
    option.addEventListener("click", function () {
      go(option);
    });
  });

  // A click on the backdrop, outside the box, closes it.
  dialog.addEventListener("click", function (event) {
    if (event.target === dialog) dialog.close();
  });
})();
