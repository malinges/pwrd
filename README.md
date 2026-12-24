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
    make package      # Arch package of the committed HEAD, in .build/
    make test-integration  # check the systemd sandbox on this machine (root, via pkexec)

The D-Bus tests start a private dbus-daemon; the compatibility tests also run
the installed power-profiles-daemon and powerprofilesctl against it, and skip
when they are missing.

## Use

    pwrctl status
    pwrctl set performance
    pwrctl override epp=balance_power boost=off
    pwrctl config edit

The configuration format is documented in [docs/examples/pwrd.toml](docs/examples/pwrd.toml).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
