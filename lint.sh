#!/usr/bin/env bash
# Check the plugin for mistakes before it is built: run by CI on every pull
# request and push to main, and safe to run locally (changes no files).
#   php -l      .php files, PHP scripts, .page files and their Cond= lines
#   ShellCheck  bash scripts, build.sh and this script
#   node        syntax of the <script> blocks in .page files
#   xmllint     the .plg (template and committed copy) and the other XML files
#   tests/*.sh  any test scripts, each must exit 0
set -uo pipefail
cd "$(dirname "$0")" || exit 2

fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
need() { command -v "$1" >/dev/null || { echo "missing tool: $1"; exit 2; }; }
check() { # check <label> <cmd...>: run cmd, report and count a failure
    local label=$1; shift
    if out=$("$@" 2>&1); then echo "ok    $label"; else echo "FAIL  $label"; printf '%s\n' "$out" | sed 's/^/      /'; fail=1; fi
}
need php; need shellcheck; need node; need xmllint

# Files under src/ split by what they are (by extension, or by shebang).
php_files=() sh_files=(build.sh lint.sh) page_files=()
while IFS= read -r -d '' f; do
    case "$f" in
        *.php) php_files+=("$f") ;;
        *.page) page_files+=("$f") ;;
        *) case "$(head -n1 "$f")" in
               '#!'*php*) php_files+=("$f") ;;
               '#!'*bash*|'#!'*/sh) sh_files+=("$f") ;;
           esac ;;
    esac
done < <(find src -type f -print0 | sort -z)
for f in tests/*.sh; do [ -f "$f" ] && sh_files+=("$f"); done

echo "== PHP"
for f in "${php_files[@]}" "${page_files[@]}"; do check "$f" php -l "$f"; done
# A page's Cond= line is a PHP expression that Unraid evals.
for f in "${page_files[@]}"; do
    cond=$(sed -n '/^---$/q; s/^Cond="\(.*\)"$/\1/p' "$f")
    [ -n "$cond" ] || continue
    printf '<?php return (%s);\n' "$cond" > "$tmp/cond.php"
    check "$f Cond=" php -l "$tmp/cond.php"
done

echo "== Shell"
for f in "${sh_files[@]}"; do check "$f" shellcheck -x "$f"; done

echo "== JavaScript"
for f in "${page_files[@]}"; do
    # Each <script> block on its own, with inline PHP (<?=...?>) as a placeholder.
    awk -v out="$tmp/$(basename "$f")" '
        /<script[ >]/ { n++; on=1; next }
        /<\/script>/  { on=0; next }
        on { gsub(/<\?(=|php)?[^?]*\?>/, "PHP"); print > (out "." n ".js") }
    ' "$f"
    for js in "$tmp/$(basename "$f")".*.js; do
        [ -f "$js" ] && check "$f <script> ${js##*.page.}" node --check "$js"
    done
done

echo "== XML"
# The template with its ##placeholders## filled in, as build.sh would.
sed -e 's/##version##/2000.01.01/' -e 's/##md5##/00000000000000000000000000000000/' \
    -e 's/##changes##/- lint/' template/snapshot-browser.plg > "$tmp/template.plg"
check "template/snapshot-browser.plg" xmllint --noout "$tmp/template.plg"
for f in snapshot-browser.plg plugins/*.xml ca_profile.xml icon.svg; do
    [ -f "$f" ] && check "$f" xmllint --noout "$f"
done

if compgen -G 'tests/*.sh' >/dev/null; then
    echo "== Tests"
    for f in tests/*.sh; do check "$f" bash "$f"; done
fi

[ $fail = 0 ] && echo "All checks passed." || echo "Some checks failed."
exit $fail
