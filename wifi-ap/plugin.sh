# shellcheck shell=bash disable=SC2034
# Read by ../build.sh and ../lint.sh, from this folder.
pkg_dir=src          # packed into the .tgz, unpacked into /usr/local/emhttp/plugins/<name>
notes_paths=(.)      # release notes: commits touching this folder since the last release

# The daemon, as one static program that needs nothing installed.
prebuild() {
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o src/scripts/wifi-ap .
}
gofmt_clean() { gofmt -d .; [ -z "$(gofmt -l .)" ]; }
lint_extra() {
    echo "== wifi-ap: Go"
    need go
    check "wifi-ap gofmt" gofmt_clean
    check "wifi-ap vet" go vet ./...
    check "wifi-ap tests" go test ./...
    # Needs root and Linux, so it isn't run here.
    check "wifi-ap/test/integration.sh" shellcheck -S warning test/integration.sh
}
