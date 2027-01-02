# shellcheck shell=bash disable=SC2034
# Read by ../build.sh and ../lint.sh, from this folder.
pkg_dir=src          # packed into the .tgz, unpacked into /usr/local/emhttp/plugins/<name>
notes_paths=(.)      # release notes: commits touching this folder since the last release

# prebuild [<name> <folder>]: the policy engine (autosnap/), as one static
# program that needs nothing installed.
# next/build.sh builds it for another plugin name.
prebuild() {
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
        -ldflags="-s -w -X github.com/mowmdown/unraid-plugins/snapshot-browser/unraid.Plugin=${1:-snapshot-browser}" -o "${2:-src}/scripts/autosnap" ./autosnap
}
gofmt_clean() { gofmt -d autosnap unraid; [ -z "$(gofmt -l autosnap unraid)" ]; }
lint_extra() {
    echo "== snapshot-browser: Go"
    need go
    check "snapshot-browser gofmt" gofmt_clean
    check "snapshot-browser vet" go vet ./...
    check "snapshot-browser tests" go test ./...
    check "snapshot-browser/next/build.sh" shellcheck -x next/build.sh
}
