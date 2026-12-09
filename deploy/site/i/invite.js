// backupwithfriends.com/i: reads a bwf invite from this page's address
// after the # (contracts §34). A browser never sends that part to the web
// server. This script checks the invite's form, shows it, and on request
// opens the person's own server's Accept page (through /accept/link)
// with the invite after the # there too. It sends the invite nowhere
// else: no requests, no storage, no logging. The address bar keeps the link, so that a reload or a
// bookmark still works (the link is in the friend's chat anyway).
(function () {
  "use strict";
  var $ = function (id) { return document.getElementById(id); };
  $("nojs").hidden = true;

  // The invite: bwf1:<26 base32 characters>@host[:port] (contracts §3.1).
  // Spaces and zero-width characters that chat apps insert are removed, as
  // the server does when it parses the invite.
  function readInvite() {
    var h = window.location.hash;
    if (!h || h.length < 2) { return ""; }
    var s;
    try { s = decodeURIComponent(h.slice(1)); } catch (e) { return ""; }
    s = s.replace(/[\s\u200b-\u200d\u2060\ufeff]/g, "");
    if (!/^bwf1:[a-z2-7]{26}@[a-z0-9.:\[\]-]{1,270}$/i.test(s)) { return ""; }
    return s;
  }

  // A new link pasted into this tab changes only the fragment: read it
  // again from the start.
  window.addEventListener("hashchange", function () { window.location.reload(); });

  var invite = readInvite();
  if (!invite) {
    $("noinvite").hidden = false;
    return;
  }
  $("invite").value = invite;
  $("meeting-point").textContent = invite.slice(invite.indexOf("@") + 1);
  $("invite-box").hidden = false;
  $("open-box").hidden = false;

  $("copy-invite").addEventListener("click", function () {
    var field = $("invite");
    var said = $("copied");
    var done = function () { said.textContent = "Copied."; };
    var byHand = function () { field.focus(); field.select(); said.textContent = "Selected: copy it with Ctrl-C (or Cmd-C)."; };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(invite).then(done, byHand);
    } else {
      byHand();
    }
  });

  // The person's own server: the address they type (default the web UI on
  // this computer), its Accept page, the invite after the #.
  $("open-server").addEventListener("click", function () {
    var err = $("server-error");
    err.textContent = "";
    var addr = $("server").value.trim();
    if (addr === "") { addr = "https://localhost:8420"; }
    if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(addr)) { addr = "https://" + addr; }
    var u;
    try { u = new URL(addr); } catch (e) { u = null; }
    if (!u || (u.protocol !== "https:" && u.protocol !== "http:") || u.username || u.password) {
      err.textContent = "That is not a web address. Type your server's address, such as https://192.168.1.10:8420.";
      return;
    }
    // /accept/link first: it goes on to /accept from the server's own
    // page, so the browser sends the server's sign-in cookie (contracts
    // §34.4).
    u.pathname = "/accept/link";
    u.search = "";
    u.hash = encodeURIComponent(invite).replace(/%3A/gi, ":").replace(/%40/gi, "@");
    window.location.assign(u.href);
  });
})();
