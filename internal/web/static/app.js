// bwf web UI: progressive enhancement only. Every page works without
// this script: the buttons it shows stay hidden and the text can be
// selected by hand. No inline script anywhere (the CSP forbids it).
(function () {
  "use strict";
  // Copy buttons: <button data-copy="ELEMENT-ID" hidden>.
  document.querySelectorAll("button[data-copy]").forEach(function (btn) {
    var el = document.getElementById(btn.getAttribute("data-copy"));
    if (!el) { return; }
    var label = btn.textContent;
    btn.hidden = false;
    btn.addEventListener("click", function () {
      // innerText keeps the line breaks of a <pre> and the rows of a table.
      var text = el.tagName === "TEXTAREA" ? el.value : (el.innerText || el.textContent);
      var done = function () { btn.textContent = "Copied"; setTimeout(function () { btn.textContent = label; }, 2000); };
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
  // An invite in the address's fragment (contracts §34). The page at
  // backupwithfriends.com/i opens /accept#INVITE on the person's own
  // server. A browser never sends the fragment to the server, so it is in
  // no request and no log; this script reads it here and nowhere else. It
  // only fills the field: nothing is submitted until the person presses
  // "Accept and pair".
  var hashInvite = (function () {
    var h = window.location.hash;
    if (!h || h.length < 2) { return ""; }
    var s;
    try { s = decodeURIComponent(h.slice(1)); } catch (e) { return ""; }
    s = s.replace(/[\s\u200b-\u200d\u2060\ufeff]/g, "");
    return /^bwf1:[a-z2-7]{26}@[a-z0-9.:\[\]-]{1,270}$/i.test(s) ? s : "";
  })();
  if (hashInvite) {
    // The first stop (/accept/link, reached from another site without
    // the session cookie): go on to /accept from here, so the cookie is
    // sent. replace() keeps this stop out of the history.
    if (document.getElementById("accept-link")) {
      window.location.replace("/accept" + window.location.hash);
      return;
    }
    var inviteField = document.getElementById("invite");
    if (inviteField && inviteField.form && inviteField.form.id === "accept-form") {
      if (!inviteField.value) { inviteField.value = hashInvite; }
      // Drop the fragment from the address bar (and this history entry's
      // address), so a reload or a copied address does not carry it.
      if (window.history && window.history.replaceState) {
        window.history.replaceState(null, "", window.location.pathname + window.location.search);
      }
    }
    // Not signed in yet: /accept sent the browser here. Keep the fragment
    // on the form's address and ask to go back to /accept after signing in.
    var loginForm = document.getElementById("login-form");
    if (loginForm) {
      var next = document.createElement("input");
      next.type = "hidden";
      next.name = "next";
      next.value = "/accept";
      loginForm.appendChild(next);
      loginForm.setAttribute("action", "/login" + window.location.hash);
    }
  }
  // Print button on the recovery sheet.
  document.querySelectorAll("button[data-print]").forEach(function (btn) {
    btn.hidden = false;
    btn.addEventListener("click", function () { window.print(); });
  });
})();
