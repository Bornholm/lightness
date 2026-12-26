// lightness: the layers of the pages. A link to the address of a dialog,
// "#id", opens it over the page; an element marked data-dialog-close closes
// it. Without this script the link still shows it, through :target.
(function () {
  "use strict";
  function named(hash) {
    var el = hash.length > 1 ? document.getElementById(hash.slice(1)) : null;
    return el && el.matches("dialog.layer") && typeof el.showModal === "function" ? el : null;
  }

  document.addEventListener("click", function (event) {
    var target = event.target;
    if (!target || !target.closest) return;
    // A click on the backdrop, outside the box, closes it.
    if (target.matches("dialog.layer[open]")) return target.close();
    var link = target.closest("a[href]");
    if (!link) return;
    if (link.hasAttribute("data-dialog-close")) {
      var open = link.closest("dialog[open]");
      if (!open) return;
      event.preventDefault();
      return open.close();
    }
    var href = link.getAttribute("href");
    var dialog = href.charAt(0) === "#" ? named(href) : null;
    if (!dialog || event.ctrlKey || event.metaKey || event.shiftKey) return;
    event.preventDefault();
    if (!dialog.open) dialog.showModal();
  });

  // The page was opened at the address of a dialog.
  var first = named(window.location.hash);
  if (first) {
    window.history.replaceState(null, "", window.location.pathname + window.location.search);
    first.showModal();
  }
})();
