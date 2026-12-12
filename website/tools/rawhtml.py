"""Lists text that a Markdown page would lose on the website: anything
that looks like an HTML tag (<name>, <26 characters>) outside code
blocks and code spans. Hugo drops raw HTML, so the reader would not see
it. HTML comments and autolinks (<https://...>) are fine.

Usage: python3 -I rawhtml.py FILE.md...   (exit 1 when something is found)
"""
import re
import sys

tag = re.compile(r"<(?!!--)(?![a-z]+://)(?!/?(?:br|kbd|sub|sup)\b)[A-Za-z/][^>\n]*>")
found = False
for name in sys.argv[1:]:
    fence = None
    with open(name, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            m = re.match(r"\s*(```+|~~~+)", line)
            if m:
                if fence is None:
                    fence = m.group(1)[:3]
                elif line.strip().startswith(fence):
                    fence = None
                continue
            if fence is not None:
                continue
            text = re.sub(r"(`+).*?\1", "", line)
            for t in tag.findall(text):
                print(f"{name}:{n}: {t} would not show on the website (put it in backticks)")
                found = True
sys.exit(1 if found else 0)
