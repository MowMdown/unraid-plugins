#!/usr/bin/env bash
# Build the plugin package and publish a GitHub release.
#   ./build.sh            build + release
#   ./build.sh --local    build the .tgz and snapshot-browser.plg only
#   VERSION=2026.12.14a ./build.sh   pick the version yourself
# The version is today's date (YYYY.MM.DD); when a release for today already
# exists it gets the next free letter: 2026.12.14, 2026.12.14a, 2026.12.14b...
# Release notes (commits since the last tag) go on the GitHub release and on
# top of the .plg's <CHANGES>, which keeps the notes of earlier versions.
set -euo pipefail
cd "$(dirname "$0")"

name="snapshot-browser"
local_only=false
[ "${1:-}" = "--local" ] && local_only=true

# Tags of earlier releases: the remote's when it can be reached, plus local ones.
tags=$( { git ls-remote --tags --refs origin 2>/dev/null | sed 's|.*refs/tags/||'; git tag; } | sort -u)
taken() { printf '%s\n' "$tags" | grep -qxF "$1"; }
if [ -n "${VERSION:-}" ]; then
    version=$VERSION
else
    today=$(date '+%Y.%m.%d')
    version=$today
    for l in {a..z}; do taken "$version" || break; version=$today$l; done
    taken "$version" && { echo "No free version left for $today"; exit 1; }
fi

if ! $local_only; then
    gh auth status >/dev/null
    [ -z "$(git status --porcelain)" ] || { echo "Commit your changes first."; exit 1; }
    taken "$version" && { echo "Tag $version exists; pick another VERSION"; exit 1; }
fi

echo "Building $version..."
echo "$version" > src/VERSION

pkg="$name-$version.tgz"
owner=(--owner=0 --group=0)
tar --version 2>/dev/null | grep -q GNU || owner=(--uid 0 --gid 0)
COPYFILE_DISABLE=1 tar "${owner[@]}" --exclude .DS_Store -czf "$pkg" -C src .

md5=$(md5sum "$pkg" 2>/dev/null | awk '{print $1}' || true)
[ -n "$md5" ] || md5=$(md5 -q "$pkg")

# Changes since the last release: the last commit that touched the .plg.
last=$(git log -1 --format=%H -- "$name.plg" 2>/dev/null || true)
# Merge commits and earlier "Release ..." commits are left out.
changes=$(git log --no-merges --pretty='- %s' ${last:+"$last"..HEAD} 2>/dev/null | grep -v '^- Release [0-9]' || true)
[ -n "$changes" ] || changes="- Initial release"
# Escape for XML: commit messages can contain & < >.
changes_xml=$(printf '%s' "$changes" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')

# Notes of earlier versions, from the committed .plg: its <CHANGES> body, with
# the "###&version;" heading spelled out as the version it had.
# Rebuilding the version the .plg already has replaces its section.
history=""
if [ -f "$name.plg" ]; then
    prev=$(sed -n 's/^<!ENTITY version *"\([^"]*\)">.*/\1/p' "$name.plg")
    history=$(sed -n '/^<CHANGES>$/,/^<\/CHANGES>$/{/^<\/\{0,1\}CHANGES>$/d;p;}' "$name.plg" |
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
' "template/$name.plg" > "$name.plg"
if command -v xmllint >/dev/null; then xmllint --noout "$name.plg"; fi

if $local_only; then
    echo "Built $pkg and $name.plg (not released)."
    exit 0
fi

git add "$name.plg"
git commit -m "Release $version"
git tag "$version"
git push origin HEAD "$version"
gh release create "$version" "$pkg" --title "$version" --notes "$changes"
echo "Released $version"
