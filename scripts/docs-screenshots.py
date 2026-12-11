#!/usr/bin/env python3
"""Helper of scripts/docs-screenshots.sh: web sessions, page files,
placeholders and the screenshots themselves. Standard library only (PIL is
used for trimming when it is installed).

The script keeps its state in a work directory (argument --work):

  secrets.tsv   VALUE <tab> PLACEHOLDER lines: a secret of this run and what
                to write in its place in every output
  sessions/     one JSON file per machine: base URL and session cookie
  pages/        the pages as saved: NAME.html (styles inlined, scripts removed)
  leaks.txt     what must not appear in any output (one literal per line)

Commands (all print what they did on one line):

  signin   MACHINE BASE LINKFILE   use a one-time sign-in link (first line of LINKFILE)
  anon     MACHINE BASE            a session that is not signed in (what a new browser sees)
  get      MACHINE PATH NAME [k=v ...]    fetch a page, save it as NAME
  form     MACHINE PATH NAME k=v ...      fetch a form page, fill it in, save it
  post     MACHINE PATH NAME k=v ...      post a form (with the CSRF token), save the page it ends on
  secret   VALUE PLACEHOLDER              remember a secret
  leak     LITERAL                        remember something that must not appear
  clean    FILE...                        replace secrets and machine details in text files
  render   OUTDIR                         screenshot every saved page into OUTDIR/NAME.png
  crop     NAME HEIGHT                    keep only the top HEIGHT pixels of NAME.png
  gate     FILE...                        fail if a file holds a secret or a leak
"""
import glob
import html
import http.client
import json
import os
import re
import shutil
import ssl
import subprocess
import sys
import tempfile
import urllib.parse

WORK = None


def die(msg):
    print("docs-screenshots.py: " + msg, file=sys.stderr)
    sys.exit(1)


def p(*a):
    return os.path.join(WORK, *a)


# ---- placeholders ----------------------------------------------------------

# Patterns that are secrets whatever their value.
PATTERNS = [
    (re.compile(r"bwfdev1:[a-z2-7]{20,}(@[A-Za-z0-9.:\[\]_-]+)?"), "bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org"),
    (re.compile(r"bwf1:[a-z2-7]{10,}(@[A-Za-z0-9.:\[\]_-]+)?"), "bwf1:EXAMPLE-INVITE@rendezvous.example.org"),
    (re.compile(r"\b(?:[a-z2-7]{4}-){7}[a-z2-7]{4}\b"), "xxxx-xxxx-xxxx-xxxx-xxxx-xxxx-xxxx-xxxx"),
    (re.compile(r"/signin\?token=[A-Za-z0-9_-]+"), "/signin?token=EXAMPLE"),
]


def read_pairs(name):
    out = []
    try:
        with open(p(name)) as f:
            for line in f:
                line = line.rstrip("\n")
                if line:
                    out.append(line.split("\t", 1))
    except FileNotFoundError:
        pass
    return out


def clean_text(s):
    # Secrets of this run first (longest first), then the patterns, then
    # the machine details: they are listed in rules.tsv as FROM <tab> TO,
    # or "re:PATTERN" <tab> TO.
    for v, ph in sorted(read_pairs("secrets.tsv"), key=lambda x: -len(x[0])):
        s = s.replace(v, ph)
    for rx, ph in PATTERNS:
        s = rx.sub(ph, s)
    for a, b in read_pairs("rules.tsv"):
        if a.startswith("re:"):
            s = re.sub(a[3:], b, s)
        else:
            s = s.replace(a, b)
    return s


TABLE_HEAD = re.compile(r"^( *)[A-Z]+(?: [A-Z]+)*(?: {2,}[A-Z]+(?: [A-Z]+)*)+ *$")


def clean_tables(t):
    """clean_text for a transcript, keeping its tables aligned: a table (a
    header line in capitals, then rows up to a blank line) is cut into
    cells at the header's columns, each cell is cleaned, and the columns
    are laid out again, since a placeholder is rarely as long as what it
    replaces."""
    lines = t.split("\n")
    out = []
    i = 0
    while i < len(lines):
        m = TABLE_HEAD.match(lines[i])
        if not m:
            out.append(clean_text(lines[i]))
            i += 1
            continue
        indent = len(m.group(1))
        head = lines[i].rstrip()
        starts = [indent] + [x.end() for x in re.finditer(r" {2,}", head[indent:])]
        starts = [indent] + [indent + x for x in starts[1:]]
        rows = []
        while i < len(lines) and lines[i].strip():
            l = lines[i]
            cells = []
            for k, st in enumerate(starts):
                end = starts[k + 1] if k + 1 < len(starts) else len(l)
                cells.append(clean_text(l[st:end]).strip())
            rows.append(cells)
            i += 1
        widths = [max(len(r[k]) for r in rows) for k in range(len(starts))]
        for r in rows:
            out.append((" " * indent + "".join(c.ljust(w + 2) for c, w in zip(r[:-1], widths)) + r[-1]).rstrip())
    return "\n".join(out)


def leaks():
    try:
        with open(p("leaks.txt")) as f:
            return [l.rstrip("\n") for l in f if l.strip()]
    except FileNotFoundError:
        return []


def gate_text(name, s):
    bad = []
    for lit in leaks():
        if lit and lit in s:
            bad.append("holds %r" % lit)
    for v, _ in read_pairs("secrets.tsv"):
        if v and v in s:
            bad.append("holds a secret of this run")
    for rx, _ in PATTERNS:
        for m in rx.finditer(s):
            if "EXAMPLE" not in m.group(0) and "xxxx-xxxx" not in m.group(0):
                bad.append("holds an unreplaced secret-like string")
    if bad:
        die("%s: %s" % (name, "; ".join(sorted(set(bad)))))


# ---- sessions --------------------------------------------------------------


def load_session(m):
    try:
        with open(p("sessions", m + ".json")) as f:
            return json.load(f)
    except FileNotFoundError:
        die("no session for %s: run signin first" % m)


def save_session(m, s):
    os.makedirs(p("sessions"), exist_ok=True)
    with open(p("sessions", m + ".json"), "w") as f:
        json.dump(s, f)


def conn_for(base):
    u = urllib.parse.urlsplit(base)
    if u.scheme == "https":
        ctx = ssl.create_default_context()
        # A server's certificate is self-signed; this is a private throwaway
        # world on this computer.
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        return http.client.HTTPSConnection(u.hostname, u.port, context=ctx, timeout=60)
    return http.client.HTTPConnection(u.hostname, u.port, timeout=60)


def request(s, method, path, body=None):
    """One request with the session's cookie; the cookie jar and the CSRF
    token are updated. Returns status, headers, text."""
    c = conn_for(s["base"])
    hdr = {"Host": urllib.parse.urlsplit(s["base"]).netloc}
    if s.get("cookie"):
        hdr["Cookie"] = "; ".join("%s=%s" % kv for kv in s["cookie"].items())
    if body is not None:
        hdr["Content-Type"] = "application/x-www-form-urlencoded"
        hdr["Origin"] = s["base"]
        hdr["Referer"] = s["base"] + "/"
    c.request(method, path, body=body, headers=hdr)
    r = c.getresponse()
    data = r.read().decode("utf-8", "replace")
    for k, v in r.getheaders():
        if k.lower() == "set-cookie":
            nv = v.split(";", 1)[0]
            name, _, val = nv.partition("=")
            s.setdefault("cookie", {})[name] = val
    m = re.search(r'name="csrf" value="([^"]*)"', data)
    if m:
        s["csrf"] = html.unescape(m.group(1))
    c.close()
    return r.status, dict(r.getheaders()), data


def follow(s, status, hdr, data, limit=6):
    while status in (301, 302, 303) and limit > 0:
        loc = hdr.get("Location") or hdr.get("location")
        loc = urllib.parse.urlsplit(loc)
        path = loc.path + ("?" + loc.query if loc.query else "")
        status, hdr, data = request(s, "GET", path)
        s["last"] = path
        limit -= 1
    return status, hdr, data


# ---- pages -----------------------------------------------------------------

_css = {}


def inline(s, data):
    """Make a page standalone: its stylesheet inlined, no scripts, no
    automatic refresh."""
    if s["base"] not in _css:
        st, _, css = request(s, "GET", "/static/style.css")
        _css[s["base"]] = css if st == 200 else ""
    data = re.sub(r'<link rel="stylesheet" href="/static/style.css">', lambda m: "<style>" + _css[s["base"]] + "</style>", data)
    data = re.sub(r"<link rel=\"icon\"[^>]*>", "", data)
    data = re.sub(r"<script\b.*?</script>", "", data, flags=re.S)
    data = re.sub(r'<meta http-equiv="refresh"[^>]*>', "", data)
    return data


def fill(data, vals):
    """Put values into a form: text inputs get value=, textareas their
    content, checkboxes and radios are checked by value, selects pick the
    option. Used to show a form as a person would have filled it."""
    for k, v in vals.items():
        if k.startswith("_"):
            continue
        esc = html.escape(v, quote=True)
        ta = re.compile(r'(<textarea\b[^>]*\bname="%s"[^>]*>)(.*?)(</textarea>)' % re.escape(k), re.S)
        if ta.search(data):
            data = ta.sub(lambda m: m.group(1) + html.escape(v) + m.group(3), data, count=1)
            continue
        sel = re.compile(r'(<select\b[^>]*\bname="%s"[^>]*>)(.*?)(</select>)' % re.escape(k), re.S)
        if sel.search(data):
            def pick(m):
                inner = re.sub(r"\s+selected(?:=\"[^\"]*\")?", "", m.group(2))
                inner = re.sub(r'(<option\b[^>]*value="%s")' % re.escape(esc), r"\1 selected", inner, count=1)
                return m.group(1) + inner + m.group(3)
            data = sel.sub(pick, data, count=1)
            continue
        found = False

        def one(m):
            nonlocal found
            tag = m.group(0)
            ty = re.search(r'type="([^"]*)"', tag)
            ty = ty.group(1) if ty else "text"
            if ty in ("checkbox", "radio"):
                tv = re.search(r'value="([^"]*)"', tag)
                if (tv.group(1) if tv else "on") != v and v not in ("1", "on", "true"):
                    return tag
                found = True
                return re.sub(r"\s*/?>$", " checked>", tag) if " checked" not in tag else tag
            found = True
            if re.search(r'\bvalue="[^"]*"', tag):
                return re.sub(r'\bvalue="[^"]*"', 'value="%s"' % esc, tag)
            return re.sub(r"\s*/?>$", ' value="%s">' % esc, tag)

        data = re.sub(r'<input\b[^>]*\bname="%s"[^>]*>' % re.escape(k), one, data)
    return data


def note_codes(data):
    """A code on a page is a secret of this run: remember it (so that every
    output replaces it) and leave the last one in WORK/last_code for the
    script to use."""
    for rx, ph in PATTERNS[:2]:
        for m in rx.finditer(html.unescape(data)):
            with open(p("secrets.tsv"), "a") as f:
                f.write("%s\t%s\n" % (m.group(0), ph))
            with open(p("last_code"), "w") as f:
                f.write(m.group(0) + "\n")


def save_page(name, s, data, vals=None):
    note_codes(data)
    data = inline(s, data)
    if vals:
        data = fill(data, vals)
    data = clean_text(data)
    gate_text("page " + name, data)
    os.makedirs(p("pages"), exist_ok=True)
    with open(p("pages", name + ".html"), "w") as f:
        f.write(data)


def kv(args):
    out = {}
    for a in args:
        k, _, v = a.partition("=")
        out[k] = v
    return out


# ---- screenshots -----------------------------------------------------------

BG_TOLERANCE = 6


def trim(path, margin=24):
    try:
        from PIL import Image, ImageChops
    except ImportError:
        return
    im = Image.open(path).convert("RGB")
    bg = Image.new("RGB", im.size, im.getpixel((im.size[0] - 1, im.size[1] - 1)))
    diff = ImageChops.difference(im, bg).convert("L").point(lambda v: 255 if v > BG_TOLERANCE else 0)
    box = diff.getbbox()
    if not box:
        return
    h = min(im.size[1], box[3] + margin)
    for name, most in read_pairs("crops.tsv"):
        if os.path.basename(path) == name + ".png":
            h = min(h, int(most))
    # 256 colours are plenty for a page and keep the file small.
    im.crop((0, 0, im.size[0], h)).quantize(256).save(path, optimize=True)


def firefox():
    for c in ("firefox", "/usr/bin/firefox"):
        f = shutil.which(c)
        if f:
            return f
    die("firefox not found")


def render(outdir, only=None):
    os.makedirs(outdir, exist_ok=True)
    prof = tempfile.mkdtemp(prefix="ffprof", dir=p())
    n = 0
    try:
        for f in sorted(glob.glob(p("pages", "*.html"))):
            name = os.path.basename(f)[:-5]
            if only and name not in only:
                continue
            out = os.path.join(outdir, name + ".png")
            r = subprocess.run(
                [firefox(), "--headless", "--no-remote", "--profile", prof, "--window-size=1280,3200", "--screenshot", out, "file://" + f],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=120,
            )
            if r.returncode != 0 or not os.path.exists(out):
                die("firefox failed on " + name)
            trim(out)
            n += 1
    finally:
        shutil.rmtree(prof, ignore_errors=True)
    print("rendered %d pages" % n)


# ---- addresses -------------------------------------------------------------


def claim(n):
    """Hold n loopback addresses of 127.100.0.0 to 127.254.255.255 by
    listening on TCP port 30999 on each, the way internal/testnet does, so
    that no test run or other tool takes them; print them on one line and
    wait until the process is killed."""
    import random
    import socket
    import time

    held, addrs = [], []
    while len(addrs) < n:
        ip = "127.%d.%d.%d" % (random.randint(100, 254), random.randint(0, 255), random.randint(1, 254))
        sk = socket.socket()
        try:
            sk.bind((ip, 30999))
            sk.listen(1)
        except OSError:
            sk.close()
            continue
        held.append(sk)
        addrs.append(ip)
    print(" ".join(addrs), flush=True)
    while True:
        time.sleep(3600)


def freeport(kind, host):
    import socket

    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM if kind == "tcp" else socket.SOCK_DGRAM)
    s.bind((host, 0))
    print(s.getsockname()[1])


def confirm_sheet(bwf, sock):
    """Confirm the recovery sheet the way a person does (bwf recovery
    confirm asks for four words of it by position), so that the first-run
    wizard can go on. The words are not printed."""
    out = subprocess.run([bwf, "--socket", sock, "recovery", "show", "--json"], capture_output=True, text=True, check=True).stdout
    rows = json.loads(out)["rows"]
    pr = subprocess.Popen([bwf, "--socket", sock, "recovery", "confirm"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, bufsize=0)
    seen = b""
    answered = 0
    while answered < 4:
        ch = pr.stdout.read(1)
        if not ch:
            break
        seen += ch
        m = re.search(rb"row (\d+), word (\d+)\): $", seen)
        if m:
            pr.stdin.write((rows[int(m.group(1)) - 1][int(m.group(2)) - 1] + "\n").encode())
            pr.stdin.flush()
            answered += 1
            seen = b""
    pr.stdin.close()
    rest = pr.stdout.read().decode("utf-8", "replace")
    pr.wait()
    if pr.returncode != 0:
        die("recovery confirm failed: " + rest.strip())
    print("recovery sheet confirmed")


def run_tty(argv):
    """Run a command on a terminal (some output, such as a backup's progress
    line, is printed only there) and print what it wrote, with the
    terminal's line ends turned into plain ones."""
    import pty

    chunks = []

    def read(fd):
        d = os.read(fd, 4096)
        chunks.append(d)
        return d

    # pty.spawn also copies everything to our standard output: point that at
    # /dev/null while it runs.
    sys.stdout.flush()
    saved = os.dup(1)
    null = os.open(os.devnull, os.O_WRONLY)
    os.dup2(null, 1)
    try:
        st = pty.spawn(argv, read)
    finally:
        os.dup2(saved, 1)
        os.close(saved)
        os.close(null)
    out = b"".join(chunks).decode("utf-8", "replace").replace("\r\n", "\n")
    out = re.sub(r"[^\n]*\r(?!\n)", "", out)
    sys.stdout.write(out)
    return os.waitstatus_to_exitcode(st)


# ---- main ------------------------------------------------------------------


def main(argv):
    global WORK
    if len(argv) >= 3 and argv[1] == "tty":
        sys.exit(run_tty(argv[2:]))
    if len(argv) >= 4 and argv[1] == "confirm-sheet":
        confirm_sheet(argv[2], argv[3])
        return
    if len(argv) >= 4 and argv[1] == "freeport":
        freeport(argv[2], argv[3])
        return
    if len(argv) >= 3 and argv[1] == "claim":
        claim(int(argv[2]))
        return
    if len(argv) < 3 or argv[1] != "--work":
        die("usage: docs-screenshots.py --work DIR COMMAND ...")
    WORK = argv[2]
    cmd, a = argv[3], argv[4:]
    if cmd == "confirm-sheet":
        confirm_sheet(a[0], a[1])
        return
    if cmd == "tty":
        sys.exit(run_tty(a))
    if cmd == "signin":
        m, base, linkfile = a
        with open(linkfile) as f:
            link = f.readline().strip()
        u = urllib.parse.urlsplit(link)
        # A server's link from loopback is plain http (DECISIONS "Plain
        # HTTP on loopback for servers") and works only so: the session
        # uses the link's origin.
        if u.scheme and u.netloc:
            base = u.scheme + "://" + u.netloc
        s = {"base": base, "cookie": {}, "csrf": ""}
        st, hdr, data = request(s, "GET", u.path + "?" + u.query)
        save_session(m, s)
        print("signed in %s: %d" % (m, st))
        if st != 200:
            die("the sign-in link was refused (%d)" % st)
    elif cmd == "anon":
        m, base = a
        save_session(m, {"base": base, "cookie": {}, "csrf": ""})
        print("session of %s without sign-in" % m)
    elif cmd == "get" or cmd == "form":
        m, path, name = a[:3]
        vals = kv(a[3:])
        s = load_session(m)
        st, hdr, data = follow(s, *request(s, "GET", path))
        save_session(m, s)
        save_page(name, s, data, vals if cmd == "form" else None)
        print("%s %s -> %d" % (cmd, path, st))
    elif cmd == "post":
        m, path, name = a[:3]
        vals = kv(a[3:])
        s = load_session(m)
        if not s.get("csrf"):
            follow(s, *request(s, "GET", "/"))
        vals["csrf"] = s.get("csrf", "")
        s["last"] = ""
        body = urllib.parse.urlencode(vals)
        st, hdr, data = follow(s, *request(s, "POST", path, body))
        save_session(m, s)
        if st >= 400:
            die("post %s answered %d: %s" % (path, st, re.sub(r"\s+", " ", re.sub(r"<[^>]*>", " ", re.sub(r"<style>.*?</style>", "", data, flags=re.S)))[:300]))
        if name != "-":
            save_page(name, s, data)
        loc = ""
        print("post %s -> %d %s" % (path, st, s.get("last", "")))
    elif cmd == "secret":
        v, ph = a
        with open(p("secrets.tsv"), "a") as f:
            f.write("%s\t%s\n" % (v, ph))
    elif cmd == "crop":
        with open(p("crops.tsv"), "a") as f:
            f.write("%s\t%s\n" % (a[0], a[1]))
    elif cmd == "rule":
        with open(p("rules.tsv"), "a") as f:
            f.write("%s\t%s\n" % (a[0], a[1]))
    elif cmd == "leak":
        with open(p("leaks.txt"), "a") as f:
            f.write(a[0] + "\n")
    elif cmd == "clean":
        for fn in a:
            with open(fn) as f:
                t = f.read()
            with open(fn, "w") as f:
                f.write(clean_tables(t))
    elif cmd == "gate":
        for fn in a:
            with open(fn) as f:
                gate_text(fn, f.read())
    elif cmd == "json":
        d = json.load(sys.stdin)
        for k in a[0].split("."):
            d = d[int(k)] if isinstance(d, list) else d[k]
        print(d)
    elif cmd == "text":
        for n in a:
            with open(p("pages", n + ".html")) as f:
                t = f.read()
            t = re.sub(r"<style>.*?</style>|<head>.*?</head>", "", t, flags=re.S)
            t = re.sub(r"<[^>]*>", " ", t)
            print(re.sub(r"\s+", " ", html.unescape(t)).strip())
    elif cmd == "render":
        render(a[0], a[1:] or None)
    else:
        die("unknown command " + cmd)


if __name__ == "__main__":
    main(sys.argv)
