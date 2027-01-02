#!/usr/bin/env bash
# Build one plugin's package and publish a GitHub release.
#   ./build.sh <plugin>            build + release
#   ./build.sh <plugin> --local    build the .tgz and <plugin>.plg only
#   VERSION=2026.12.14a ./build.sh <plugin>   pick the version yourself
# <plugin> is a folder with a plugin.sh (see snapshot-browser/plugin.sh).
# The version is today's date (YYYY.MM.DD); when that plugin already has a
# release for today it gets the next free letter: 2026.12.14, 2026.12.14a...
# Releases are tagged <plugin>-<version>, so plugins don't share versions.
# Release notes (commits since the last release that touched the plugin) go on
# the GitHub release and on top of the .plg's <CHANGES>, which keeps the notes
# of earlier versions. The .plg is written to the repo root, where its
# pluginURL points.
set -euo pipefail
cd "$(dirname "$0")"
root=$PWD

name=${1:-}
if [ -z "$name" ] || [ ! -f "$name/plugin.sh" ]; then
    echo "usage: ./build.sh <plugin> [--local]"
    echo "plugins: $(for f in */plugin.sh; do printf '%s ' "${f%/plugin.sh}"; done)"
    exit 2
fi
local_only=false
[ "${2:-}" = "--local" ] && local_only=true

pkg_dir="" notes_paths=(.)
# shellcheck disable=SC2317,SC2329 # a plugin.sh may replace it
prebuild() { :; }
# shellcheck source=snapshot-browser/plugin.sh
. "$name/plugin.sh"
[ -n "$pkg_dir" ] || { echo "$name/plugin.sh: set pkg_dir"; exit 2; }

# Tags of earlier releases: the remote's when it can be reached, plus local ones.
tags=$( { git ls-remote --tags --refs origin 2>/dev/null | sed 's|.*refs/tags/||'; git tag; } | sort -u)
taken() { grep -qxF "$name-$1" <<<"$tags"; }
if [ -n "${VERSION:-}" ]; then
    version=$VERSION
else
    today=$(date '+%Y.%m.%d')
    version=$today
    for l in {a..z}; do taken "$version" || break; version=$today$l; done
    taken "$version" && { echo "No free version left for $today"; exit 1; }
fi
tag="$name-$version"

if ! $local_only; then
    gh auth status >/dev/null
    [ -z "$(git status --porcelain)" ] || { echo "Commit your changes first."; exit 1; }
    taken "$version" && { echo "Tag $tag exists; pick another VERSION"; exit 1; }
fi

echo "Building $name $version..."
plg="$root/$name.plg"
pkg="$root/$name-$version.tgz"
(
    cd "$name"
    prebuild "$name" "$pkg_dir"
    echo "$version" > "$pkg_dir/VERSION"
    cp "$root/LICENSE" "$pkg_dir/LICENSE"   # the GPL goes with every copy
    owner=(--owner=0 --group=0)
    grep -q GNU <<<"$(tar --version 2>/dev/null)" || owner=(--uid 0 --gid 0)
    COPYFILE_DISABLE=1 tar "${owner[@]}" --exclude .DS_Store -czf "$pkg" -C "$pkg_dir" .
)

md5=$(md5sum "$pkg" 2>/dev/null | awk '{print $1}' || true)
[ -n "$md5" ] || md5=$(md5 -q "$pkg")

# Changes since the last release (the last commit that touched the .plg), in
# this plugin's folder. Merge commits and "Release ..." commits are left out.
last=$(git log -1 --format=%H -- "$name.plg" 2>/dev/null || true)
paths=()
# Plain string join, not GNU realpath -m (macOS has no -m).
for p in "${notes_paths[@]}"; do r="$name/${p#./}"; r=${r%/.}; paths+=(":(top)${r%/}"); done
# A commit whose body has "- " lines gives those as its notes (a short list
# of the major changes); any other commit gives its subject. A bullet's
# wrapped lines are joined onto it, up to a blank line or the next bullet.
changes=$(git log --no-merges --format='%x1e%s%n%b' ${last:+"$last"..HEAD} -- "${paths[@]}" 2>/dev/null |
    awk 'BEGIN { RS = "\036" } NF { n = split($0, l, "\n"); out = ""; b = ""
        for (i = 2; i <= n; i++) {
            if (l[i] ~ /^- /) { if (b != "") out = out b "\n"; b = l[i] }
            else if (b != "" && l[i] ~ /[^ ]/) { sub(/^ +/, "", l[i]); b = b " " l[i] }
            else if (b != "") { out = out b "\n"; b = "" }
        }
        if (b != "") out = out b "\n"
        printf "%s", (out != "" ? out : "- " l[1] "\n") }' | grep -vE '^- Release ([^ ]+ )?[0-9]' || true)
# A rebuild with nothing new (Run workflow) says so; only a first release is "Initial".
[ -n "$changes" ] || changes=$([ -n "$last" ] && echo "- Rebuild, no changes" || echo "- Initial release")
# Escape for XML: commit messages can contain & < >.
changes_xml=$(printf '%s' "$changes" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')

# Notes of earlier versions, from the committed .plg: its <CHANGES> body, with
# the "###&version;" heading spelled out as the version it had.
# Rebuilding the version the .plg already has replaces its section.
history=""
if [ -f "$plg" ]; then
    prev=$(sed -n 's/^<!ENTITY version *"\([^"]*\)">.*/\1/p' "$plg")
    history=$(sed -n '/^<CHANGES>$/,/^<\/CHANGES>$/{/^<\/\{0,1\}CHANGES>$/d;p;}' "$plg" |
        PREV="$prev" SAME="$([ "$prev" = "$version" ] && echo 1)" awk '
          $0 == "###&version;" { if (ENVIRON["SAME"]) { skip = 1; next } $0 = "###" ENVIRON["PREV"] }
          skip && /^###/ { skip = 0 }
          !skip { print }' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' | sed '/./,$!d')
fi
changes_xml=$(printf '###&version;\n%s%s' "$changes_xml" "${history:+$'\n\n'$history}")

# Plain-string replace (no regex/& surprises in commit messages).
VERSION_V="$version" MD5_V="$md5" CHANGES_V="$changes_xml" awk '
  function rep(s, k, v,   i) { while ((i = index(s, k)) > 0) s = substr(s, 1, i-1) v substr(s, i+length(k)); return s }
  { l = rep($0, "##version##", ENVIRON["VERSION_V"]); l = rep(l, "##md5##", ENVIRON["MD5_V"]); print rep(l, "##changes##", ENVIRON["CHANGES_V"]) }
' "$name/template.plg" > "$plg"
if command -v xmllint >/dev/null; then xmllint --noout "$plg"; fi

if $local_only; then
    echo "Built $(basename "$pkg") and $name.plg (not released)."
    exit 0
fi

git add "$name.plg"
git commit -m "Release $name $version"
git tag "$tag"
git push origin HEAD "$tag"
gh release create "$tag" "$pkg" --title "$name $version" --notes "$changes"
echo "Released $tag"
