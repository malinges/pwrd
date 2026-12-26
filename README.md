# pwrd

Power control daemon for the Lenovo Legion Pro 5 16ADR10, on Linux. It maps the platform profile and the power source
(battery, USB-C, full-power charger) to CPU settings, remembers the profile used on each power
source, and serves the power-profiles-daemon D-Bus API so existing clients keep working.

Status: in development. See [docs/design.md](docs/design.md).

## Hardware support

pwrd is written for and tested on one laptop, the Legion Pro 5 16ADR10. It needs:

- amd-pstate in active mode, for the CPU settings;
- exactly one platform profile handler, with the profiles `low-power`, `balanced`,
  `performance`, `max-power` and `custom`;
- a mains supply named `ADP0`. The charger type comes from this model's embedded
  controller, or from sysfs with less detail when that can't be read;
- optionally, the `ryzen_smu` module, for the CPU temperature cap (`max_temp`).

It also follows this model's firmware rule: `performance`, `max-power` and `custom` only run
on the slim-tip charger, not on battery or USB-C. Other laptops may have different rules, and
Intel CPUs are not supported.

## Compatibility with power-profiles-daemon

pwrd serves the D-Bus API of power-profiles-daemon (ppd) 0.30: profiles, holds, battery
awareness and change signals. ppd stays installed, with its service masked, because it
provides `powerprofilesctl` and the D-Bus and polkit files for its names.

Not implemented:

- ppd's actions (`trickle_charge`, `amdgpu_panel_power`, `amdgpu_dpm`): the list of actions
  is empty;
- `PerformanceDegraded`, which is always empty;
- ppd's `--block-driver` and `--block-action` options.

Different by design:

- `performance` is only offered on the slim-tip charger;
- `max-power` and `custom` are reported as `performance`;
- Fn+Q releases holds;
- the last profile is remembered per power source.

[docs/ppd-compat.md](docs/ppd-compat.md) has the full contract and every deviation.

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

    pwrctl
    pwrctl set performance
    pwrctl override epp=balance_power boost=off
    pwrctl config edit
    pwrctl config resolve
    pwrctl monitor
    pwrctl doctor

The package installs [dist/pwrd.toml](dist/pwrd.toml) as `/etc/pwrd/pwrd.toml`;
its format is documented in `pwrd.toml(5)` ([docs/man/pwrd.toml.5](docs/man/pwrd.toml.5)).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
