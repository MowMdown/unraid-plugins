#!/usr/bin/env bash
# Check plugins for mistakes before they are built: run by CI on every pull
# request and push to main, and safe to run locally (changes no files).
#   ./lint.sh                 every plugin (each folder with a plugin.sh)
#   ./lint.sh snapshot-browser   just that one
# For each plugin, over the files in its pkg_dir:
#   php -l      .php files, PHP scripts, .page files and their Cond= lines
#   ShellCheck  bash scripts (plus build.sh and this script)
#   node        syntax of .js files and the <script> blocks in .page files
#   xmllint     template.plg, the committed .plg, its CA template
#   tests/*.sh  any test scripts in the plugin folder, each must exit 0
#   lint_extra  anything else the plugin's plugin.sh defines (Go tests, ...)
# Also ca_profile.xml, the other XML files under ca/ and the Docker
# templates under templates/.
set -uo pipefail
cd "$(dirname "$0")" || exit 2
root=$PWD

fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
need() { command -v "$1" >/dev/null || { echo "missing tool: $1"; exit 2; }; }
check() { # check <label> <cmd...>: run cmd, report and count a failure
    local label=$1; shift
    if out=$("$@" 2>&1); then echo "ok    $label"; else echo "FAIL  $label"; printf '%s\n' "$out" | sed 's/^/      /'; fail=1; fi
}
need php; need shellcheck; need node; need xmllint

if [ $# -gt 0 ]; then plugins=("$@"); else
    plugins=(); for f in */plugin.sh; do plugins+=("${f%/plugin.sh}"); done
fi

echo "== Repo"
for f in build.sh lint.sh; do check "$f" shellcheck -x "$f"; done
for f in ca_profile.xml ca/*.xml templates/*.xml; do [ -f "$f" ] && check "$f" xmllint --noout "$f"; done

lint_plugin() { # in a subshell, from the plugin's folder
    local name=$1
    cd "$root/$name" || { echo "FAIL  $name: no such folder"; exit 1; }
    pkg_dir=""
    # shellcheck disable=SC2317,SC2329 # a plugin.sh may replace it
    lint_extra() { :; }
    # shellcheck source=snapshot-browser/plugin.sh
    . ./plugin.sh
    [ -n "$pkg_dir" ] || { echo "FAIL  $name/plugin.sh: pkg_dir not set"; exit 1; }

    # Files in the package split by what they are (by extension, or by shebang).
    # ${x[@]+"${x[@]}"} below: the bash of macOS fails on an empty list.
    local php_files=() sh_files=(plugin.sh) page_files=() js_files=() f
    while IFS= read -r -d '' f; do
        case "$f" in
            *.php) php_files+=("$f") ;;
            *.page) page_files+=("$f") ;;
            *.js) js_files+=("$f") ;;
            *) case "$(head -c 64 "$f" | head -n1)" in
                   '#!'*php*) php_files+=("$f") ;;
                   '#!'*bash*|'#!'*/sh) sh_files+=("$f") ;;
               esac ;;
        esac
    done < <(find "$pkg_dir" -type f -size -1024k -print0 | sort -z)
    for f in tests/*.sh; do [ -f "$f" ] && sh_files+=("$f"); done

    echo "== $name: PHP"
    for f in ${php_files[@]+"${php_files[@]}"} ${page_files[@]+"${page_files[@]}"}; do check "$name/$f" php -l "$f"; done
    # A page's Cond= line is a PHP expression that Unraid evals.
    for f in ${page_files[@]+"${page_files[@]}"}; do
        cond=$(sed -n '/^---$/q; s/^Cond="\(.*\)"$/\1/p' "$f")
        [ -n "$cond" ] || continue
        printf '<?php return (%s);\n' "$cond" > "$tmp/cond.php"
        check "$name/$f Cond=" php -l "$tmp/cond.php"
    done

    echo "== $name: Shell"
    for f in "${sh_files[@]}"; do check "$name/$f" shellcheck -x "$f"; done

    echo "== $name: JavaScript"
    for f in ${js_files[@]+"${js_files[@]}"}; do check "$name/$f" node --check "$f"; done
    for f in ${page_files[@]+"${page_files[@]}"}; do
        # Each <script> block on its own, with inline PHP (<?=...?>) as a placeholder.
        awk -v out="$tmp/$(basename "$f")" '
            /<script[ >]/ { n++; on=1; next }
            /<\/script>/  { on=0; next }
            on { gsub(/<\?(=|php)?[^?]*\?>/, "PHP"); print > (out "." n ".js") }
        ' "$f"
        for js in "$tmp/$(basename "$f")".*.js; do
            [ -f "$js" ] && check "$name/$f <script> ${js##*.page.}" node --check "$js"
        done
        rm -f "$tmp/$(basename "$f")".*.js
    done

    echo "== $name: XML"
    # The template with its ##placeholders## filled in, as build.sh would.
    sed -e 's/##version##/2000.01.01/' -e 's/##md5##/00000000000000000000000000000000/' \
        -e 's/##changes##/- lint/' template.plg > "$tmp/template.plg"
    check "$name/template.plg" xmllint --noout "$tmp/template.plg"
    [ -f "../$name.plg" ] && check "$name.plg" xmllint --noout "../$name.plg"
    for f in *.svg; do [ -f "$f" ] && check "$name/$f" xmllint --noout "$f"; done

    if compgen -G 'tests/*.sh' >/dev/null; then
        echo "== $name: Tests"
        for f in tests/*.sh; do check "$name/$f" bash "$f"; done
    fi

    lint_extra
    exit $fail
}
for p in "${plugins[@]}"; do (lint_plugin "$p") || fail=1; done

[ $fail = 0 ] && echo "All checks passed." || echo "Some checks failed."
exit $fail
