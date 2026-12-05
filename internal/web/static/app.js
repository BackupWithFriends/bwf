// bwf web UI: progressive enhancement only. Every page works without
// this script: the buttons it shows stay hidden and the text can be
// selected by hand. No inline script anywhere (the CSP forbids it).
(function () {
  "use strict";
  // Copy buttons: <button data-copy="ELEMENT-ID" hidden>.
  document.querySelectorAll("button[data-copy]").forEach(function (btn) {
    var el = document.getElementById(btn.getAttribute("data-copy"));
    if (!el) { return; }
    btn.hidden = false;
    btn.addEventListener("click", function () {
      var text = el.value !== undefined && el.tagName === "TEXTAREA" ? el.value : el.textContent;
      var done = function () { btn.textContent = "Copied"; setTimeout(function () { btn.textContent = "Copy"; }, 2000); };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done, function () { select(el); });
      } else {
        select(el);
      }
    });
  });
  // Select the element's text, for copying by hand.
  function select(el) {
    if (el.select) { el.select(); return; }
    var range = document.createRange();
    range.selectNodeContents(el);
    var sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  }
  // Print button on the recovery sheet.
  document.querySelectorAll("button[data-print]").forEach(function (btn) {
    btn.hidden = false;
    btn.addEventListener("click", function () { window.print(); });
  });
})();
