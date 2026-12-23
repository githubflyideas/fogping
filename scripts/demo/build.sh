#!/bin/sh
# Builds the static demo of the web UI into $1 (default dist-demo): the page
# as shipped, plus demo.js, which answers the page's /api/ requests in the
# browser from simulated links. Serve the directory as plain files (GitHub Pages).
set -e
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
out=${1:-$root/dist-demo}
rm -rf "$out"; mkdir -p "$out/demo"
# echarts.min.js still ships with the binary but the page no longer loads it;
# copy it only if the page asks for it.
if grep -q 'src="/static/echarts.min.js"' "$root/static/index.html"; then
  mkdir -p "$out/static"; cp "$root/static/echarts.min.js" "$out/static/"
fi
cp "$here/demo.js" "$out/demo/demo.js"
# The site lives under /fogping/, so an absolute asset path becomes relative;
# demo.js loads before the page's own script, and a ribbon says what this is.
sed -e 's#src="/static/echarts.min.js"#src="static/echarts.min.js"#' \
    -e '1,/<\/title>/s#</title>#</title>\n<script src="demo/demo.js"></script>\n<style>.demo-ribbon{position:sticky;top:0;z-index:100;padding:6px 12px;text-align:center;font:13px system-ui,sans-serif;background:\#1f7a4d;color:\#fff}.demo-ribbon a{color:\#fff;text-decoration:underline}</style>#' \
    "$root/static/index.html" > "$out/index.html"
grep -q 'src="/static/' "$out/index.html" && { echo "build.sh: an absolute /static/ path is left in index.html" >&2; exit 1; }
# Exactly once: the page's own script also writes </title> (an SVG tooltip),
# and a second injection there would cut that script short.
[ "$(grep -c 'demo/demo.js' "$out/index.html")" = 1 ] || { echo "build.sh: demo.js must be injected once, after the page's <title>" >&2; exit 1; }
touch "$out/.nojekyll"
echo "demo built in $out"
