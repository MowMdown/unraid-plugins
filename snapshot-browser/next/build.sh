#!/usr/bin/env bash
# Builds snapshot-browser-next: what is on the next branch, as a plugin of its
# own, so it can be tried without a release of snapshot-browser.
#   next/build.sh [<output folder>]     (default: the current one)
# Makes <name>-<version>.tgz and <name>.plg. The version is <build>-<commit>:
# Unraid only offers an update whose version sorts after the installed one, and
# commit hashes alone are in no order. BUILD is the workflow's run number; it is 0
# in a local build, so the next one from GitHub always updates that.
# It has its own folder and settings (install.xml has what else is different).
set -euo pipefail
out=$(cd "${1:-.}" && pwd)
cd "$(dirname "$0")/.."
name=snapshot-browser-next
commit=$(git rev-parse --short=7 HEAD)
version=$(printf '%05d-%s' "$((10#${BUILD:-0}))" "$commit")

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp -R src "$tmp/src"
rm -f "$tmp/src/scripts/autosnap"
# Its paths on the server. Names on the pools (zfs properties, holds, snapshots)
# stay the same: both plugins know each other's copies.
find "$tmp/src" -type f -exec perl -pi -e "s{plugins/snapshot-browser(?![\\w-])}{plugins/$name}g" {} +
# shellcheck source=plugin.sh
. ./plugin.sh
prebuild "$name" "$tmp/src"
echo "$version" >"$tmp/src/VERSION"
pkg="$out/$name-$version.tgz"
tar --owner=0 --group=0 -czf "$pkg" -C "$tmp/src" .

# What the branch has that main doesn't, newest first.
notes=$(git log --no-merges -n 30 --format='- %s (%h)' origin/main..HEAD | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')
MD5=$(md5sum "$pkg" | cut -d' ' -f1) NAME=$name VERSION=$version NOTES=${notes:-- The same as main} perl -pe '
    BEGIN { local $/; open my $f, "<", "next/install.xml" or die; $install = <$f> }
    s{(ENTITY name +")[^"]*}{$1$ENV{NAME}};
    s{(ENTITY pluginURL +")[^"]*}{$1https://github.com/mowmdown/unraid-plugins/releases/download/$ENV{NAME}/$ENV{NAME}.plg};
    s{releases/download/&name;-&version;}{releases/download/&name;};
    s{##version##}{$ENV{VERSION}}; s{##md5##}{$ENV{MD5}};
    s{##changes##}{###&version;\n$ENV{NOTES}};
    $_ = "$install\n$_" if /^<FILE / && !$done++;
' template.plg >"$out/$name.plg"
if command -v xmllint >/dev/null; then xmllint --noout "$out/$name.plg"; fi
echo "Built $name $version"
