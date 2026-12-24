# pwrd

Power control daemon for Linux laptops. It maps the platform profile and the power source
(battery, USB-C, full-power charger) to CPU settings, remembers the profile used on each power
source, and serves the power-profiles-daemon D-Bus API so existing clients keep working.

Status: in development. See [docs/design.md](docs/design.md).

## Build

    make build        # static, cgo-free binaries in bin/
    make test         # unit tests
    make test-race    # unit tests with the race detector (needs cgo)
    make lint         # gofmt, go vet, staticcheck (pinned in tools.mod)

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
