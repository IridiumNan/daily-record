"use strict";

(function () {
  var list = document.getElementById("field-list");
  var template = document.getElementById("field-row-template");
  var addButton = document.getElementById("add-field");
  if (!list || !template || !addButton) {
    return;
  }

  var MAX_FIELDS = 50;

  function rows() {
    return list.querySelectorAll(".field-row");
  }

  function refreshAddButton() {
    addButton.disabled = rows().length >= MAX_FIELDS;
  }

  addButton.addEventListener("click", function () {
    if (rows().length >= MAX_FIELDS) {
      return;
    }
    list.appendChild(template.content.cloneNode(true));
    var all = rows();
    var added = all[all.length - 1];
    var input = added.querySelector('input[name="label"]');
    if (input) {
      input.focus();
    }
    refreshAddButton();
  });

  list.addEventListener("click", function (event) {
    var button = event.target.closest(".remove-field");
    if (!button) {
      return;
    }
    var row = button.closest(".field-row");
    if (!row) {
      return;
    }
    if (rows().length <= 1) {
      // Keep one row so the submitted form always has a field slot.
      var label = row.querySelector('input[name="label"]');
      var select = row.querySelector('select[name="type"]');
      if (label) {
        label.value = "";
        label.focus();
      }
      if (select) {
        select.value = "rating";
      }
      return;
    }
    row.remove();
    refreshAddButton();
  });

  refreshAddButton();
})();
