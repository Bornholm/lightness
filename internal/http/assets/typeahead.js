// lightness: a select marked data-typeahead becomes a field that filters its
// options as one types, on every word, without case nor accents. The arrows
// move in the list, Enter picks, Escape leaves the value as it was. The
// select stays in the form, hidden, and carries the value. Without this
// script it works as it is.
(function () {
  "use strict";

  // The same rule as filterModels in web/src/lib/models.ts: change both.
  function fold(text) {
    return text.normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();
  }

  var count = 0;

  // The name of the field: its aria-label, or the text of its label without
  // the options, since the list then sits inside that label.
  function labelOf(select) {
    if (select.getAttribute("aria-label")) return select.getAttribute("aria-label");
    var label = select.labels && select.labels[0];
    if (!label) return "";
    var copy = label.cloneNode(true);
    Array.prototype.forEach.call(copy.querySelectorAll("select"), function (node) {
      node.remove();
    });
    return copy.textContent.replace(/\s+/g, " ").trim();
  }

  function enhance(select) {
    count += 1;
    var name = "typeahead-" + count;
    var label = labelOf(select);
    var options = Array.prototype.map.call(select.options, function (option) {
      return { value: option.value, text: option.textContent.trim(), key: fold(option.textContent.replace(" · ", " ") + " " + option.value) };
    });

    var wrap = document.createElement("span");
    wrap.className = "typeahead";
    var input = document.createElement("input");
    input.type = "text";
    input.setAttribute("role", "combobox");
    if (label) input.setAttribute("aria-label", label);
    input.setAttribute("aria-expanded", "false");
    input.setAttribute("aria-controls", name + "-list");
    input.setAttribute("aria-autocomplete", "list");
    input.autocomplete = "off";
    input.spellcheck = false;
    var list = document.createElement("ul");
    list.id = name + "-list";
    list.className = "typeahead-list";
    list.setAttribute("role", "listbox");
    list.hidden = true;
    var empty = document.createElement("p");
    empty.className = "typeahead-list typeahead-empty";
    empty.setAttribute("role", "status");
    empty.hidden = true;

    select.parentNode.insertBefore(wrap, select);
    wrap.appendChild(input);
    wrap.appendChild(list);
    wrap.appendChild(empty);
    wrap.appendChild(select);
    select.hidden = true;
    select.tabIndex = -1;

    var open = false;
    var shown = [];
    var active = 0;

    function current() {
      return options[select.selectedIndex] || null;
    }

    function rest() {
      var chosen = current();
      input.value = chosen ? chosen.text : "";
      input.placeholder = "";
    }

    function render() {
      list.textContent = "";
      shown.forEach(function (option, i) {
        var item = document.createElement("li");
        item.id = name + "-option-" + i;
        item.setAttribute("role", "option");
        item.setAttribute("aria-selected", i === active ? "true" : "false");
        if (i === active) item.className = "active";
        // « Name · detail »: the name stands out, the detail follows.
        var cut = option.text.indexOf(" · ");
        var strong = document.createElement("span");
        strong.className = "typeahead-name";
        strong.textContent = cut < 0 ? option.text : option.text.slice(0, cut);
        item.appendChild(strong);
        if (cut >= 0) {
          var detail = document.createElement("span");
          detail.className = "typeahead-detail";
          detail.textContent = option.text.slice(cut);
          item.appendChild(detail);
        }
        item.addEventListener("mousedown", function (event) {
          event.preventDefault();
          pick(option);
        });
        list.appendChild(item);
      });
      list.hidden = !open || shown.length === 0;
      empty.hidden = !open || shown.length > 0;
      empty.textContent = "Aucun choix ne correspond à « " + input.value.trim() + " ».";
      input.setAttribute("aria-expanded", open ? "true" : "false");
      if (open && shown.length) {
        input.setAttribute("aria-activedescendant", name + "-option-" + active);
        var item = list.children[active];
        if (item && item.scrollIntoView) item.scrollIntoView({ block: "nearest" });
      } else {
        input.removeAttribute("aria-activedescendant");
      }
    }

    function filter() {
      var words = fold(input.value).split(/\s+/).filter(Boolean);
      shown = options.filter(function (option) {
        return words.every(function (word) {
          return option.key.indexOf(word) >= 0;
        });
      });
      active = Math.min(active, Math.max(shown.length - 1, 0));
    }

    function hint() {
      var chosen = current();
      input.placeholder = chosen ? chosen.text : "Filtrer";
    }

    function start() {
      if (open) return;
      open = true;
      var chosen = current();
      hint();
      input.value = "";
      filter();
      active = Math.max(shown.indexOf(chosen), 0);
      render();
    }

    function close() {
      open = false;
      rest();
      render();
      // Still focused, after Escape or a pick, the field selects the choice it
      // shows: what one types or pastes then replaces it.
      if (document.activeElement === input) input.select();
    }

    function pick(option) {
      select.value = option.value;
      select.dispatchEvent(new Event("change", { bubbles: true }));
      close();
    }

    input.addEventListener("focus", start);
    input.addEventListener("click", start);
    input.addEventListener("blur", close);
    function typed() {
      hint();
      open = true;
      active = 0;
      filter();
      render();
    }

    input.addEventListener("input", typed);
    // The arrows drop the selection close() makes. Closed, whatever writes in
    // the field or erases from it starts a new filter: a key, a paste, a drop,
    // a phone's keyboard. ModelPick in Chat.tsx does the same: change both.
    input.addEventListener("beforeinput", function (event) {
      if (open || !/^(insert|delete)/.test(event.inputType)) return;
      // A composition cannot be stopped: it replaces what is selected.
      if (!event.cancelable) return input.select();
      event.preventDefault();
      var text = event.data;
      if (text === null && event.dataTransfer) text = event.dataTransfer.getData("text/plain");
      input.value = event.inputType.indexOf("insert") === 0 ? text || "" : "";
      typed();
    });
    input.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        event.preventDefault();
        if (!open) return start();
        if (!shown.length) return;
        active = (active + (event.key === "ArrowDown" ? 1 : -1) + shown.length) % shown.length;
        render();
      } else if (event.key === "Enter" && !event.isComposing) {
        // Enter picks: it does not send the form.
        event.preventDefault();
        if (open && shown[active]) pick(shown[active]);
        else start();
      } else if (event.key === "Escape" && open) {
        event.preventDefault();
        close();
      } else if (event.key === "Tab") {
        if (open) close();
      }
    });

    rest();
  }

  Array.prototype.forEach.call(document.querySelectorAll("select[data-typeahead]"), enhance);
})();
