#!/usr/bin/env bash
# Builds snapshot-browser-next: what is on the next branch, as a plugin of its
# own, so it can be tried without a release of snapshot-browser.
#   next/build.sh [<output folder>]     (default: the current one)
# Makes <name>-<version>.tgz and <name>.plg. A local build's version is its commit.
# One from GitHub is <build>-<commit>, BUILD being the workflow's run number: Unraid
# only offers an update that sorts after the installed one, and commits are in no order.
# It has its own folder and settings (install.xml has what else is different).
set -euo pipefail
outPath=$(cd "${1:-.}" && pwd)
cd "$(dirname "$0")/.."
pluginName=snapshot-browser-next
commit=$(git rev-parse --short=7 HEAD)
version=$commit
if [ -n "${BUILD:-}" ]; then version=$(printf '%05d-%s' "$((10#$BUILD))" "$commit"); fi

tempPath=$(mktemp -d)
trap 'rm -rf "$tempPath"' EXIT
cp -R src "$tempPath/src"
rm -f "$tempPath/src/scripts/autosnap"
# Its paths on the server. Names on the pools (zfs properties, holds, snapshots)
# stay the same: both plugins know each other's copies.
find "$tempPath/src" -type f -exec perl -pi -e "s{plugins/snapshot-browser(?![\\w-])}{plugins/$pluginName}g" {} +
# shellcheck source=plugin.sh
. ./plugin.sh
prebuild "$pluginName" "$tempPath/src"
echo "$version" >"$tempPath/src/VERSION"
cp ../LICENSE "$tempPath/src/LICENSE"   # the GPL goes with every copy
packagePath="$outPath/$pluginName-$version.tgz"
tar --owner=0 --group=0 -czf "$packagePath" -C "$tempPath/src" .

# What the branch has that main doesn't, newest first.
notes=$(git log --no-merges -n 30 --format='- %s (%h)' origin/main..HEAD | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')
MD5=$(md5sum "$packagePath" | cut -d' ' -f1) NAME=$pluginName VERSION=$version NOTES=${notes:-- The same as main} perl -pe '
    BEGIN { local $/; open my $f, "<", "next/install.xml" or die; $install = <$f> }
    s{(ENTITY name +")[^"]*}{$1$ENV{NAME}};
    s{(ENTITY pluginURL +")[^"]*}{$1https://github.com/mowmdown/unraid-plugins/releases/download/$ENV{NAME}/$ENV{NAME}.plg};
    s{releases/download/&name;-&version;}{releases/download/&name;};
    s{##version##}{$ENV{VERSION}}; s{##md5##}{$ENV{MD5}};
    s{##changes##}{###&version;\n$ENV{NOTES}};
    $_ = "$install\n$_" if /^<FILE / && !$done++;
' template.plg >"$outPath/$pluginName.plg"
if command -v xmllint >/dev/null; then xmllint --noout "$outPath/$pluginName.plg"; fi
echo "Built $pluginName $version"
