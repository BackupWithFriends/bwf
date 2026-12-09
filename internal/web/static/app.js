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
      // innerText keeps the line breaks of a <pre> and the rows of a table.
      var text = el.tagName === "TEXTAREA" ? el.value : (el.innerText || el.textContent);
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
  // The folder picker (contracts §32): a tick changes the folder list at
  // once, and sizes still being counted update by themselves. Without
  // this script the same happens when the form is posted.
  var sources = document.getElementById("sources");
  function lines(ta) {
    return ta.value.split("\n").map(function (l) { return l.trim(); }).filter(function (l) { return l !== ""; });
  }
  document.querySelectorAll("input[name=pick]").forEach(function (box) {
    if (!sources) { return; }
    box.addEventListener("change", function () {
      var l = lines(sources).filter(function (p) { return p !== box.value; });
      if (box.checked) { l.push(box.value); }
      sources.value = l.join("\n");
      pollSizes(0);
    });
  });
  var sizeLine = document.getElementById("size-line");
  var polling = false;
  function sizesOf(paths) {
    var q = paths.slice(0, 64).map(function (p) { return "path=" + encodeURIComponent(p); }).join("&");
    return fetch("/folders/sizes?" + q, { credentials: "same-origin" }).then(function (r) { return r.json(); });
  }
  // pollSizes asks for the list's total and the picker's folders, and
  // asks again while something is being counted (at most 40 times).
  function pollSizes(round) {
    if (!sizeLine || (polling && round === 0) || round > 40) { return; }
    polling = true;
    var mine = sources ? lines(sources) : [];
    var spans = Array.prototype.slice.call(document.querySelectorAll("[data-size-of]"));
    var boxes = spans.map(function (sp) { return document.getElementById(sp.getAttribute("data-size-of")); });
    var total = mine.length ? sizesOf(mine).then(function (t) {
      sizeLine.textContent = t.total + (t.estimate ? " " + t.estimate : "");
      return t.counting;
    }) : Promise.resolve(false);
    if (!mine.length) { sizeLine.textContent = ""; }
    var each = boxes.length ? sizesOf(boxes.map(function (b) { return b ? b.value : ""; })).then(function (d) {
      var again = false;
      spans.forEach(function (sp, i) {
        var s = d.sizes[i];
        if (s) { sp.textContent = s.text; again = again || s.counting; }
      });
      return again;
    }) : Promise.resolve(false);
    Promise.all([total, each]).then(function (r) {
      polling = false;
      if (r[0] || r[1]) { setTimeout(function () { pollSizes(round + 1); }, 1500); }
    }, function () { polling = false; });
  }
  if (sizeLine && (sizeLine.hasAttribute("data-counting") || Array.prototype.some.call(document.querySelectorAll("[data-size-of]"), function (sp) { return sp.textContent.indexOf("counting") === 0; }))) {
    pollSizes(1);
  }
  // How long to keep (contracts §32.2): a preset fills the numbers; a
  // changed number makes it Custom.
  var keep = document.getElementById("keep");
  var nums = ["daily", "weekly", "monthly", "yearly"].map(function (k) { return [k, document.getElementById("keep_" + k)]; });
  if (keep) {
    keep.addEventListener("change", function () {
      var o = keep.options[keep.selectedIndex];
      nums.forEach(function (n) { if (n[1] && o.hasAttribute("data-" + n[0])) { n[1].value = o.getAttribute("data-" + n[0]); } });
    });
    nums.forEach(function (n) {
      if (n[1]) { n[1].addEventListener("input", function () { keep.value = "custom"; }); }
    });
  }
  // Print button on the recovery sheet.
  document.querySelectorAll("button[data-print]").forEach(function (btn) {
    btn.hidden = false;
    btn.addEventListener("click", function () { window.print(); });
  });
})();
