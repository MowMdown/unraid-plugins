# shellcheck shell=bash disable=SC2034
# Read by ../build.sh and ../lint.sh, from this folder.
pkg_dir=src          # packed into the .tgz, unpacked into /usr/local/emhttp/plugins/<name>
notes_paths=(.)      # release notes: commits touching this folder since the last release
