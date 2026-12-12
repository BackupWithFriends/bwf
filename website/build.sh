#!/usr/bin/env bash
# Build the website: deploy/site (hand-written home and invite pages)
# plus the docs pages Hugo makes from docs/ (website/hugo.toml).
#
# Usage: website/build.sh OUT        (OUT is emptied first)
#        website/build.sh --serve    (a local preview at http://127.0.0.1:1313/docs/)
#
# Needs Hugo HUGO_WANT (the version is checked: Hugo changes its
# Markdown and template behaviour between releases). It fails on a link
# to a doc that does not exist, and checks every link and picture of
# the result points to a file in it.
set -euo pipefail
HUGO_WANT=0.170.
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/.." && pwd)
v=$(hugo version 2>/dev/null || true)
case $v in
  "hugo v$HUGO_WANT"*) ;;
  *) echo "website/build.sh needs Hugo ${HUGO_WANT}x; found: ${v:-none}" >&2; exit 1 ;;
esac
export HUGO_PARAMS_REPOROOT="$repo/"
if [ "${1:-}" = "--serve" ]; then
  # The whole site as it will be served (build again to see a change).
  out=$(mktemp -d)
  trap 'rm -rf "$out"' EXIT
  "$0" "$out"
  echo "http://127.0.0.1:1313/docs/ (Ctrl-C to stop)"
  python3 -m http.server 1313 --bind 127.0.0.1 --directory "$out"
  exit
fi
out=${1:?usage: website/build.sh OUT | --serve}
mkdir -p "$out"; out=$(cd "$out" && pwd)
find "$out" -mindepth 1 -delete
cp -r "$repo/deploy/site/." "$out/"
hugo --source "$here" --destination "$out" --quiet --cleanDestinationDir=false --panicOnWarning --noBuildLock
rm -rf "$here/resources"

# Hugo drops raw HTML from the Markdown without a trace: a <word> in the
# text would be missing on the page.
find "$repo/docs" "$here/content" -name '*.md' -not -path "$repo/docs/dev/*" -not -path "$repo/docs/design/*" \
  -exec python3 -I "$here/tools/rawhtml.py" {} +

# Every local link and picture must exist in the output.
bad=0
while IFS=: read -r file ref; do
  t=${ref%%#*}
  [ -z "$t" ] && continue
  case $t in /i | /i/*) continue ;; esac
  f="$out$t"
  [ -d "$f" ] && f="$f/index.html"
  if [ ! -e "$f" ]; then echo "broken link in ${file#"$out"/}: $ref" >&2; bad=1; fi
done < <(grep -oE '(href|src)="/[^"]*"' -r "$out" --include='*.html' | sed -E 's/:(href|src)="/:/; s/"$//')
[ $bad = 0 ] || exit 1
echo "website built in $out"
