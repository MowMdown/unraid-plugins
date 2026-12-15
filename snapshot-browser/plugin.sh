# shellcheck shell=bash disable=SC2034
# Read by ../build.sh and ../lint.sh, from this folder.
pkg_dir=src          # packed into the .tgz, unpacked into /usr/local/emhttp/plugins/<name>
# Release notes: commits touching these paths since the last release. src and
# template are where the plugin lived before the repo held several plugins.
notes_paths=(. ../src ../template)
