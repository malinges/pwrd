# pwrd: power control daemon, design (v33)

## Principles
- Idiomatic at every layer.
  - **Go:** standard `cmd/` + `internal/` layout; small interfaces defined by their consumer; accept interfaces, return structs; errors wrapped with `%w` and typed where callers branch on them; `context.Context` for cancellation; table tests; `gofmt`, `go vet` and `staticcheck` clean.
  - **systemd:** `Type=dbus`, `StateDirectory=` and `ConfigurationDirectory=`, journald, declarative hardening.
  - **D-Bus:** versioned interface names, PropertiesChanged, standard error names.
  - **Filesystem:** FHS paths.
- Clean design over cleverness. Every component has one job and an honest contract. No speculative features.

## Scope
- `pwrd` (the daemon) and `pwrctl` (the CLI), in Go. They replace power-mode-listener, charger-state-listener and cpupower.service, and take over power-profiles-daemon's (ppd's) role.
- Inputs are the platform profile and the power source (battery, USB-C or the slim-tip charger). Outputs are the CPU settings (governor, EPP, boost, min and max frequency, max temperature) and the platform profile.
- Everything is configurable at runtime: the mapping from profile and power source to CPU settings, the charger rules, and temporary overrides.
- License **GPL-3.0-or-later**. *Why:* it matches ppd and the ecosystem, it allows porting ppd's GPL-3 integration tests, and a system daemon gains little from a permissive license.
- Repo `~/git/pwrd`, local-only at first. It will be published later as `github.com/malinges/pwrd`, which is already the Go module path. Installed with a PKGBUILD.

## Architecture: functional core, imperative shell
- **core** is pure.
  - `State` is an immutable value built by `Start(config, memory, observation)`. `Observe(observation, now)` and the commands (`SetProfile`, `AddHold`, `ReleaseHold`, `ReleaseOwner`, `SetOverride`, `ReplaceConfig`, ...) each return a new `State` plus `Effects` (released holds to signal, memory to save). `Desired()` gives the profile to write and the CPU settings to apply, and `WakeAt()` when to observe again without an event.
  - `NewConfig` validates the config; `internal/config` and `internal/statefile` parse the TOML text into core values.
  - Values in, values out, no I/O. *Why:* every rule can be tested exhaustively in milliseconds.
  - pwrd knows the file's value (`written`): last observed, or last written successfully, which the shell reports with `ProfileWritten`. Any other value observed is a manual change. A failed write leaves `written` alone, so the next reading isn't mistaken for a manual change.
  - The CPU settings follow the file's current value, not the one about to be written. *Why:* that is what the firmware runs.
- **ports** are interfaces owned by the engine, and adapters implement them. The engine never sees udev, sysfs or D-Bus types. *Why:* each I/O layer can be swapped for a fake in tests.
  - `Sensor[T]`: `Read`, plus `Subscribe`, which returns only once the watch is live.
  - `CPU`: `Apply`, which reads before it writes and returns what it changed.
  - `TempLimiter`: `Read` and `Write` of the temperature limit. A `Write` succeeds only once the new limit is seen in place.
  - `ProfileWriter` and `Store`.
- **engine**: one goroutine owns all state. *Why:* state changes are serialized with no locks, so there are no races.
  - Sensor signals arrive on one capacity-1 channel with non-blocking sends. *Why:* a burst coalesces into one reconcile, which gives level-triggered behaviour with a free debounce.
  - API commands come in on their own channel, each carrying a reply channel. *Why:* commands must never be dropped.
  - Startup: subscribe every sensor, then do the first reconcile. *Why:* a change during startup can't be missed.
  - Commands are served only after the first reading succeeded; until then callers wait, bounded by their context. Every D-Bus call gets 20 s, polkit included. *Why 20 s:* most clients give up after 25 s, so they see pwrd's error instead of a timeout.
  - A context only cancels the wait: once the engine has taken a command, it runs to its end and its result is returned. *Why:* a caller that gave up halfway couldn't know whether its command ran, and nobody would release its hold.
  - A watch that fails is logged and not reopened. *Why:* the 60 s resync still converges, and these sockets don't fail in practice.
  - A failed reconcile (read, write, CPU apply, state save) is retried with exponential backoff from 1 s up to the resync period, and reported in `LastError`. A command whose state change was accepted but couldn't be applied returns `ErrNotApplied`; the change stays and is retried with everything else. *Why:* the state is the intent; the hardware converges to it. Only a successful read clears a failed one: a command that applies cleanly in between leaves `LastError` and the retry as they are. *Why:* pwrd still runs on an old reading.
  - Status leaves the engine through one `Feed` per API consumer: the latest snapshot replaces the previous one and a capacity-1 channel signals it, while released holds accumulate until taken. *Why:* a slow D-Bus connection can never block the control loop, and no `ProfileReleased` signal is lost.
  - `Notify` lets anything else ask for a reconcile; the logind watch uses it on resume. *Why a separate way in:* it has no value to read, unlike a `Sensor`.
  - Changes the CPU adapter makes while pwrd's desired settings are unchanged are logged as drift (someone else wrote sysfs).
- **adapters**:
  - `sysfs` (the profile sensor via inotify, the CPU writer, the profile writer, the CPU temperature limit; the root path is configurable),
  - `uevent` (netlink),
  - `logind` (the resume signal),
  - `store` (the TOML config and state files, with durable writes),
  - `dbus` (our own interface and the ppd mirror, both thin translations into engine commands).
- **cmd/pwrd** only wires the adapters together. **cmd/pwrctl** and **cmd/pwrd-notify** are D-Bus clients, sharing `apiclient` (calls, properties and the watcher).

## Observed state and edges
- A uevent or inotify event only means "read again". An edge is a difference between two readings of the state.
  - *Why:* one plug sends several uevents, a change during suspend may send none, and a restart has no previous state. Comparing readings gives exactly one edge per real change.
- **Power source comes from the EC's adapter fields, not from power_supply.**
  - The fields live in the EC register map named `ERAX` in the DSDT; the measured values are in the firmware model.
    - `ADPT`=0 means battery.
    - `ACMO`=1 means the full-power slim-tip charger, whether or not USB-C is also plugged in.
    - `ADPI`=1 means USB-C only.
    - `ADPT`=0 with `APTS`=3 means a USB-C charger that's connected but too weak, and the firmware runs on battery. But `APTS` is set a moment after the port's uevent with no event of its own, and it stays 3 after the charger is unplugged (observed 2026-12-24), so pwrd doesn't use it: an online USB-C port on battery is the signal (see `ChargerRefused`).
    - Byte 0x50 is the adapter's wattage, confirmed by a second USB-C combo: 94 at 4.7 A (≈ 94 W), 100 at 5 A, 245 for the slim tip, 0 when refused or on battery. pwrd can report it directly, which gives the planned high-power vs low-power charger tiers.
    - `DGDF` (0xBA) is the firmware's **dGPU** power-limit level, not the CPU's. EC query `_Q1E` sends NVIDIA notification `0xD1 + DGDF` to the GPU. Measured in balanced: 0 for the slim tip, 2 for 100 W USB-C, 3 for 94 W USB-C; in low-power, 3 for 100 W USB-C. Expose it read-only for status, since pwrd doesn't control it. The firmware also tiers the **CPU** limits by charger; see the firmware model.
    - Working decode of `APTS` (the value the WMI adapter-type query returns): 0 = none or slim tip, 2 = USB-C accepted, 3 = USB-C refused.
  - *Why:* sysfs power_supply can't tell "USB-C only" from "USB-C + slim tip", but the EC can, with one reading of its state.
  - EC fields send no notification of their own. pwrd re-reads them on every power_supply uevent and on the resync. *Why:* every measured adapter change, including adding the slim tip while USB-C is in, sent at least one uevent.
  - **Read path: `ec_sys` debugfs** (`/sys/kernel/debug/ec/ec0/io`), with single-byte reads at 0xA3, 0x3E, 0x50 and 0xBA.
    - *Why:* it's the only path that provides every field we need (type, wattage, dGPU level). It's in-tree, built for the running kernel, read-only by default (`write_support=N`), and goes through the kernel EC driver's serialization.
    - `acpi_call` was rejected: it's an arbitrary-ACPI-method interface, its single `/proc` result buffer races between callers, and it returns neither the wattage nor `DGDF`.
    - A kernel patch that exposes this in `lenovo-wmi-other` or `ideapad_laptop` is the long-term target. It only means swapping this adapter.
  - **Decode:** `ADPT` and `ACMO` together mean the slim tip; `ADPT` without `ACMO` means USB-C, whatever `ADPI` says. *Why:* only `ACMO` unlocks the full modes, so any other accepted adapter (including the unexplained `ADPI`=2) is restricted, the safe reading.
  - **Guards:** the EC read is used only if both hold, otherwise pwrd falls back:
    - the DMI product matches the decoded model;
    - the SHA-256 of `/sys/firmware/acpi/tables/DSDT` matches the decoded table, so a BIOS update can't silently move the offsets.
    - The result is cached once both files were read, since neither changes while the system runs. An unreadable DSDT isn't cached and is retried.
  - pwrd opens the EC file `O_RDONLY`. *Why:* reads don't depend on `ec_sys`'s `write_support` setting, so it isn't a guard.
  - **Loading the modules:** `pwrd.service` has `Wants=` and `After=modprobe@ec_sys.service`, and the same for the optional `ryzen_smu`, whose files must exist before pwrd starts for the sandbox to open them. pwrd never loads modules itself (`ProtectKernelModules=yes`).
    - *Why:* the dependency belongs to the unit, not the system. The module is loaded only when pwrd runs, and `modprobe@` exists for exactly this case (an API in debugfs that plain access can't autoload).
    - No `modules-load.d` entry.
  - **Availability is re-checked on every resync,** level-triggered. If `ec_sys` is unloaded at runtime, the next read fails, pwrd switches to fallback and logs it. If it comes back, pwrd returns to the EC on the next resync.
  - **`PowerSourceDetectionReason`** gives the specific cause: `ok`, `module-not-loaded`, `debugfs-unavailable`, `lockdown`, `dmi-mismatch`, `dsdt-changed` or `read-error`. *Why:* each one has a different fix.
  - **Fallback when the EC read is unavailable** (ec_sys missing, lockdown, guard mismatch):
    - ADP0 offline means battery, or a refused USB-C charger when a ucsi port is online (the 60 W measurement: PD negotiated, ADP0 stayed offline);
    - ADP0 online with no ucsi port online means the slim tip;
    - ADP0 online with a ucsi port online means USB-C, even though it could be both chargers.
    - *Why:* USB-C only is the common case behind that reading. Getting "both" wrong only costs performance until USB-C is unplugged, whereas the opposite guess would advertise modes the firmware won't honour in the common case.
  - Status exposes `PowerSourceDetection` (`ec` or `fallback`), and the fallback is logged once with its reason. *Why:* a BIOS update that disables EC detection must not go unnoticed.
  - The EC read sits behind the PowerSource `Sensor` port, in its own adapter, which works as an anti-corruption layer: offsets specific to this model never leave it.
- The bus connection closing stops pwrd with an error, and systemd restarts it. *Why:* a daemon without its bus serves nobody, and reconnecting would repeat the whole startup.
- A source change only counts once the reading has been stable for about 2 s. *Why:* USB-C takes about 1 s to bring both signals up and sends a burst of uevents.
- **Allowed modes:** the slim-tip charger allows all of them. USB-C and battery allow only low-power and balanced.
- **Sources:** `battery`, `usb-c` and `slim-tip` (with or without USB-C). A USB-C charger the firmware refuses is `battery`. *Why:* the firmware runs exactly as on battery, so a separate source could only add config tables and memories that must agree with battery's, and plugging a useless charger would count as a source change.
- **`ChargerRefused`** is a separate fact, true on battery while a refused charger is plugged in, debounced with the source. On battery, it is true when a USB-C port is online, in both detection modes. *Why the port:* a port can only be online on battery if its charger isn't supplying, and its uevent arrives at once. *Why not `APTS`:* it lags without an event of its own, so the refusal waited for the 60 s resync, and it stays 3 after unplugging, so the flag never fell and only the first refusal was notified. It is only ever true on battery, so a working USB-C charger next to the slim tip, which has priority, is never reported; the ~1.1 s battery gap when the slim tip is pulled with USB-C in is absorbed by the debounce. It changes nothing pwrd decides; pwrd reports it on D-Bus so the user can be told.
  - **`pwrd-notify`**, run by the systemd user unit of the same name, shows a desktop notification each time it becomes true, and once at start if it already is. It does the same for **degraded charger detection**: `PowerSourceDetection` is `fallback` for any reason but `dmi-mismatch`. *Why:* on the supported laptop, fallback can't tell USB-C alone from USB-C with the slim tip, so pwrd may apply balanced settings while the firmware runs performance, silently; the likely cause, a BIOS update (`dsdt-changed`), needs action. *Why not `dmi-mismatch`:* on another model fallback is the normal mode. A model name that exists but can't be read is `read-error`, not `dmi-mismatch`, so it isn't excluded on this laptop. A change of reason notifies again; `LastError` doesn't notify, since its failures are retried and mostly transient. *Why a user-session agent:* a root daemon shouldn't talk to the session directly. *Why its own binary, not a pwrctl command:* it is a service, not something to type, and pwrctl stays a tool for people. *Why a property, not an event signal:* an event is lost while no agent runs (before login, during a restart); a state can always be read again. The agent subscribes to `PropertiesChanged` and to pwrd's name changing owner before its first read, then reads every property again on each signal, ignoring what the signal carries, and turns the state into an edge itself. *Why re-read instead of merging the changes:* a signal is only a hint, so a failed read, or signals that arrive out of order, is made good by the next one; nothing is polled and nothing is missed. Each notification replaces the previous one. A notification that can't be shown, for example because the desktop's service isn't up yet, ends `pwrd-notify` with an error: systemd starts it again 5 s later, and it shows what still holds. *Why not retry inside:* that is a timer and more state for what the unit already does. *Accepted:* another alert may then be shown twice.
- **Running profile = selected profile if allowed on the current source, otherwise balanced.** This is a pure core function that mirrors the firmware.
  - *Why:* the profile file only shows the selection, and nothing else reports what the firmware is actually running.
  - The CPU mapping is applied to the running profile. *Why:* on battery with custom selected, the firmware runs balanced, so balanced CPU settings are the ones that match.
- Periodic resync every 60 s, with diff-apply and drift logging. *Why:* it catches missed events and writes from other tools. logind's `PrepareForSleep` signal triggers the same reconcile on resume. *Why:* the DSDT rewrites the firmware's limits on resume, which would lift a `max_temp` cap for up to a minute; the other settings survived the suspend tests. A missed signal is covered by the resync.

## Policy
- **CPU mapping:** profile × source → governor, EPP, boost, min_freq, max_freq and max_temp. pwrd owns max freq. *Why:* everything lives in one place, and per-source caps become possible.
- **The mapping is a set of partial tables with inheritance.** A cell (profile, source) resolves each setting separately.
  - **Tables:** `[profiles.<profile>]` and `[profiles.default]`, each with source sub-tables nested as a tree: `battery`, and `charger` with its children `charger.usb-c` and `charger.slim-tip`. `[profiles.<profile>.default]` isn't accepted: it would be a second spelling of `[profiles.<profile>]`. *Why nested:* a source's chain is its path in the tree, so the precedence is visible in the table names instead of a rule to remember, each table has one spelling, and a deeper level (USB-C wattage tiers) would fit without a new rule. *Why `usb-c` and `slim-tip`, not `usb` and `ac`:* they are the source names everywhere else (status, `PowerSource`, the state file), and USB-C power is AC too.
  - **Source chains** are the paths: `battery` → (none); `charger.usb-c` → `charger` → (none); `charger.slim-tip` → `charger` → (none).
  - **Precedence: the closer source match wins; at the same source level, the specific profile beats `default`.** For balanced on USB-C the order is `balanced.charger.usb-c`, `default.charger.usb-c`, `balanced.charger`, `default.charger`, `balanced`, `default`. *Why:* a source table states a condition and a profile table a default, so a global rule such as `default.battery` with `boost = false` holds unless a profile says otherwise for that same source.
  - **`[profiles.default]` must set every setting;** every other table is partial. Every chain ends with it, so every cell resolves completely. *Why:* one rule that is simple to state and check, instead of hidden defaults below the file.
  - **Validation runs on every resolved cell** the firmware runs, plus each profile's source-less cell (read when `battery_aware` is off), whatever `battery_aware` is. An error names the cells and the tables the clashing settings came from, for example `default.charger` with `epp = "balance_power"` under the performance governor that performance inherits from `default`. pwrd never guesses which one to drop. *Why the source-less cells too:* toggling `battery_aware` through ppd can't land on an invalid config. Inherited values reaching a cell the firmware never runs are harmless.
  - **An explicit profile table is an error only if no source it matches runs that profile:** `custom.charger` is valid because the slim tip runs custom; `custom.charger.usb-c` and `performance.battery` are errors. `default.*` tables never are.
  - **`pwrctl config resolve`** prints every cell the firmware runs and the table each setting comes from, each block named after the cell's most specific table, the one to edit to change that cell alone. It parses the config with the daemon's own package, so no D-Bus method is needed. *Why:* key-level merging across two axes is otherwise hard to trace.
- **pwrd has no built-in config: the package installs `/etc/pwrd/pwrd.toml`** (`dist/pwrd.toml`, in `backup=`), and pwrd refuses to start without it. *Why:* everything that applies is in one file the user can read, with one precedence rule; an upgrade never changes behaviour silently, since pacman keeps an edited file and leaves the new one as `.pacnew`.
- **The installed config matches ppd's amd_pstate mapping, with no cap.** *Why:* pwrd works out of the box like the stock system it replaces. Personal tuning, such as performance governor and EPP in balanced, belongs in the user's edits only.
  - `default`: performance governor, EPP performance, boost on, min freq lowest nonlinear, max freq `max`, max temp `default`. *Why in default:* performance, custom and max-power share them, and so would any profile without its own table.
  - `low-power`: powersave governor, EPP power, boost off, min freq lowest.
  - `balanced`: powersave governor, EPP balance_performance; `balanced.battery`: EPP balance_power. USB-C counts as AC because ppd keys this on UPower's `OnBattery`, which is false while any charger is supplying power.
- **Frequencies are symbolic in config:** min is `lowest` or `lowest_nonlinear`, max is `max` or a kHz value. They're resolved against sysfs at apply time, *after* boost is written, because `cpuinfo_max_freq` drops to nominal when boost is off. *Why:* writing a max that was read while boost was off would keep the cap at the nominal clock once boost comes back on.
- **`max_temp`** is `default`, which leaves the limit (Tctl) as the firmware sets it, or a cap in whole °C. *Why not `max`, as in `max_freq`:* it isn't always the maximum: custom mode has its own limit, 85 °C here where 100 is allowed. *Why a cap:* capping balanced at 65 °C on the slim tip keeps the fans low under all-core load (at most 2400 of 5100 rpm after five minutes) while short bursts keep the full clock. *Why Tctl rather than a power limit:* nothing rewrites it between mode and charger changes.
  - A cap only ever lowers the firmware's limit; one above it has no effect, as with `max_freq`. So there is no maximum to check.
  - The minimum is 50. *Why:* it catches typos such as `6`. It isn't the hardware's: the SMU took every value down to 40 (tested 2026-12-26), but the CPU idles at 52 to 59 °C, so a lower cap only slows it.
  - **The hardware holds one value, which the firmware and pwrd both write,** so the pure `core.TempLimit` remembers the firmware's limit and pwrd's last write, recorded before it is tried. *Why before:* a write can take effect and still fail, when reading it back does. A reading other than that write is a new limit from the firmware, or from another program: they look the same. The target is the lower of that limit and the cap. *Why:* that one rule never raises the limit above the firmware's, respects custom mode's own setting, and restores the limit when the cap goes.
    - Accepted: if pwrd starts while its cap is still in place, it takes the cap for the firmware's limit, so a higher cap or `default` counts only from the next mode or charger change.
    - In another running mode, what pwrd reads is the firmware's limit, whatever its value. *Why:* custom mode's limit can equal the last cap, which a comparison would take for pwrd's own write.
    - A charger change that keeps the running mode doesn't make pwrd forget the firmware's limit. *Why:* the firmware may rewrite nothing, and pwrd would then take its own cap for the firmware's and never restore it. Remembering is safe either way, since that limit depends only on the mode: 100 °C in every one measured, on every charger, but custom.
    - Accepted: if custom mode's own limit is changed, while in custom, to exactly the cap in place, it is taken for pwrd's own write.
  - **pwrd leaves the limit alone until the firmware is done rewriting it:** for 2 s after a profile change, whoever makes it, and 4 s after a charger change. *Why wait:* the firmware rewrites it once at once, then again: seen up to 1 s after a profile change on USB-C (`_Q74`) and 3 s after a slim-tip plug-in (`_Q31`), traced 2026-12-26. A cap set in between is lost until the resync, and writing it could collide with the firmware's own SMU commands. Also, pwrd hears of an Fn+Q press about 30 ms before the first rewrite.
  - **Written through the `ryzen_smu` module's `smu_args` and `mp1_smu_cmd`,** command `0x3f`. *Why not `ryzenadj`:* it is a process per change with output to parse, and does far more than needed. *Why not the module's `smn` file, which ryzenadj uses:* pwrd would hardcode register addresses and run the SMU exchange itself, outside the driver's lock. *Why not the firmware's `cpu_temp`:* it only applies in custom mode, and starts at 85 °C.
    - The table is read twice, 20 ms apart, and every write is read back. *Why:* the first read after a pause can be old. The SMU can also refuse a request that comes less than about 0.7 ms after another, and the module reports that as a success, for reads and writes alike (fix proposed upstream: [ryzen_smu #68](https://github.com/amkillam/ryzen_smu/pull/68)).
    - Only power table version `0x540208` is known. With another one, or without the module, `MaxTempNotManaged` says why and the other settings still apply, as with `CpuNotManaged`. Without a cap, pwrd never touches the module.
    - Accepted: ryzenadj running at the same instant could garble a command. It drives the same SMU registers through `smn`, which locks each register access but not the whole exchange. Reading back catches a wrong temperature limit, but not a command that hit something else.
    - Accepted: if the SMU stopped answering, the module could block pwrd's engine for hours, since its retry counter wraps around (also fixed by #68).
- **EPP `default` isn't accepted.** *Why:* the kernel stores it as a concrete value and never reads it back as `default`, so diff-apply would rewrite it and report drift on every resync.
- **BatteryAware is implemented, not stubbed.** It's stored in config, true as installed. When it's false, every cell reads its profile's source-less chain (`<profile>`, then `default`): every source table is skipped. This is ppd's semantics, where the drivers stop tracking battery when the flag is off; "not battery aware" means no source condition applies, rather than picking one of the two AC sources. As installed it's identical, since the config has no charger tables. *Why:* `powerprofilesctl configure-battery-aware` keeps working, and the mirror has one fewer deviation. The firmware's mode restriction still applies regardless.
- **Charger rules** are the per-source memory, switched by `remember_profile` (default true). *Why that name:* the key names what it does. *Why:* the one rule the design calls for, with the one knob it needs; fixed per-source profiles would be a speculative second mechanism.
- **Charger rules have no default profiles.** On a source edge, write the profile remembered for the new source, if there is one. Otherwise do nothing. *Why:* the firmware already keeps a valid running mode, and the selection carries across the edge.
- **What gets remembered:** the selection made while on a source, and only modes that source allows. A choice made while a source change is still debouncing, or seen in the same reading as one, isn't remembered. *Why:* it belongs to neither source with certainty. It does win over the profile remembered for the new source when the change settles. *Why:* it is the most recent thing the user asked for.
  - Every observed change is manual, because the firmware never writes the file.
  - A selection inherited across an edge doesn't count, for example custom still selected after an unplug.
  - *Why:* this restores performance on replug after you've used quiet on battery, which the firmware alone doesn't do.
- **Boot:** apply the profile remembered for the current source, from state. If nothing is remembered, keep the firmware's mode. No rule fires at startup.
- **Holds** follow ppd's semantics:
  - only power-saver and performance can be held, and only if the profile is available;
  - a power-saver hold wins;
  - a hold is released when the holder's bus name vanishes;
  - any manual choice releases all holds: a `Set` on the ppd mirror (ppd behaviour, required for compatibility), `SetProfile` on pwrd's interface, or Fn+Q. *Why:* one consistent rule. A hold overlaid on top of Fn+Q would make Fn+Q a no-op during games, and ppd's dormant hold drops your Fn+Q choice when the game exits. Fn+Q releasing holds is a documented deviation from ppd, which keeps the hold dormant;
  - when the last hold goes, the profile returns to the manual selection.
  Holds survive unplugging. The running profile follows the firmware rule above, and the hold applies again on replug.
  Holds live only in memory and are dropped when the daemon restarts, as with ppd. *Why:* after a restart pwrd can't tell whether a holder that's still connected tried to release its hold while the daemon was down. Holders are reached through `powerprofilesctl launch` over the ppd mirror, the standard path.
- **Override (temporary CPU settings):**
  - It belongs to the manual selection. A manual change or a source change clears it.
  - Any active hold suspends it without clearing it, and it resumes after release.
  - Setting it during a hold leaves it pending until the hold ends.
  - It is never persisted.
  - It is validated against the mapping of the manual selection, which it belongs to, so one set during a hold still fits once the hold ends. A config replacement keeps it only if it still validates.
- **Write order on apply:** governor before EPP, because amd-pstate rejects any EPP other than performance while the governor is performance. Writes are skipped with one log line when amd-pstate isn't in active mode, and `CpuNotManaged` says why. *Why not `LastError`:* nothing pwrd retries can fix it, but `Cpu` alone would claim settings that aren't applied.

## D-Bus
- **Our own interface** `io.github.malinges.Pwrd1` at `/io/github/malinges/Pwrd`, on bus name `io.github.malinges.Pwrd`. This is the native API for pwrd's whole model, in its own vocabulary: the real platform profiles and power sources.
  - Properties: `PlatformProfile` (the running profile), `SelectedProfile` (the manual selection), `SelectionCause`, `AvailableProfiles`, `PowerSource`, `ChargerRefused`, `PowerSourceDetection`, `PowerSourceDetectionReason`, `AdapterWatts`, `GpuPowerLevel` (read-only, from `DGDF`), `Cpu`, `CpuNotManaged`, `MaxTempNotManaged`, `Override`, `OverrideActive`, `Holds` (read-only; holds are taken through the ppd mirror), `ConfigRevision`, `Version`, `LastError`.
  - The contract is `internal/dbusapi/io.github.malinges.Pwrd1.xml`, which documents every value.
  - **`SelectionCause`** says what made the selection: `startup` (the firmware's mode, kept), `remembered` (restored for the power source), `external` (the profile file changed outside pwrd) or `call`, with the D-Bus interface and the caller as `name[pid]`. The core records it with the selection; the API adapters name the caller while handling the call, from the bus's PID for the sender and `/proc/<pid>/comm`, falling back to what is known. *Why state, not an event:* it is a fact about the selection that status shows and a watcher turns into a log line, the same level-triggered pattern as `ChargerRefused`. *Why named at call time:* the caller still exists then; a later lookup would race its exit. *Why `external` covers Fn+Q and other writers:* both change the file the same way, and nothing else pwrd sees tells them apart (see Fn+Q in the firmware model).
  - Methods:
    - `SetProfile`, which accepts all five platform profiles;
    - `SetOverride(a{sv})` and `ClearOverride`;
    - `GetConfig` and `ReplaceConfig(toml, expected_revision)`;
    - granular setters that build a new config and go through the same Validate, save and apply path (deferred with the granular pwrctl commands).
  - Errors: `InvalidConfig`, `StaleRevision`, `NotSaved` (nothing changed) and `NotApplied` (the change is kept and retried) in our namespace; `Failed` for the rest; a polkit refusal is the standard `org.freedesktop.DBus.Error.AccessDenied` and a malformed argument `InvalidArgs`. *Why:* standard names where one exists, as ppd does for polkit.
  - **Startup order:** pwrd exports its objects, then requests `io.github.malinges.Pwrd`, the single-instance lock, before touching hardware; the ppd names follow once the first reading is applied. *Why objects first:* a client reacting to the name appearing (`pwrd-notify` after a pwrd restart) finds them; calls made before the first reading wait for it.
  - **`ConfigRevision` is the hex SHA-256 of the config file as saved.** *Why:* a content hash survives daemon restarts, so a revision read before a restart can't match a different config by accident, as a restarting counter could.
  - *Why a native interface:* the ppd API can't express custom or max-power, power sources, CPU settings or config.
  - *Why it also covers what overlaps with ppd* (profile, holds): pwrctl and the frontend need only one interface, in one vocabulary.
  - *Why `a{sv}` for CPU settings:* fields can be added without breaking the signature, the same reason ppd uses it.
  - *Why the revision check:* two editors can't silently overwrite each other's config.
- **ppd compatibility mirror:** `org.freedesktop.UPower.PowerProfiles` and the legacy `net.hadess.PowerProfiles`, member for member identical to ppd 0.30. It's a translation layer for third-party clients (Noctalia, powerprofilesctl, game-performance) and adds nothing. *Why:* the mirror stays testable as an exact clone of ppd, and the upstream namespace can never collide with our additions.
  - Documented deviations:
    1. custom and max-power are reported as `performance`;
    2. `Profiles` only lists what the current source allows (tuned-ppd does the same), so game-performance skips the hold on battery instead of the hold failing;
    3. external changes show up instantly, with no 2 s delay;
    4. Fn+Q releases holds (ppd keeps them dormant);
    5. `PropertiesChanged` carries `Actions` with its declared type, where ppd sends a value of the wrong type;
    6. a call on an unknown interface fails with `UnknownInterface`, where GDBus answers `UnknownMethod`;
    7. the last profile is remembered per power source, where ppd saves a single one.
  - The full contract, with each rule's ppd source line and test, is `docs/ppd-compat.md`. In short: `ActiveProfile` is the ppd name of the *running* profile, so it is always in `Profiles`; `Version` is `0.30`, the API version cloned; `Profiles` entries report `Driver` = `multiple`, as ppd does with a CPU and a platform driver.
  - `Actions` and `ActionsInfo` are empty, and `SetActionEnabled` fails as "unknown action". That's ppd's own behaviour when no actions exist, so it isn't a deviation.
- **Startup and single instance:**
  1. Take `io.github.malinges.Pwrd` with DO_NOT_QUEUE. It is the instance lock.
  2. Take ppd's two names. If either is already owned, exit: "power-profiles-daemon is running, mask it". *Why:* this catches ppd being unmasked by accident.
- **polkit:**
  - The mirror checks ppd's existing actions (`.switch-profile`, `.hold-profile`, `.configure-action`, `.configure-battery-aware`).
  - Our interface checks its own actions `io.github.malinges.Pwrd.set-profile`, `.override` (also for `ClearOverride`) and `.configure`; `GetConfig` needs none, since the file is world-readable. Like all of ppd's actions, they're `allow_active=yes` and `no` for inactive or remote sessions. *Why:* the person at the laptop can act without a password, nothing reachable this way can damage the machine, and it's consistent with the ppd actions the mirror already allows.
- The introspection XML of both interfaces is committed to the repo as the contract, and a test fails if what the daemon exports differs from it.

## pwrctl
- **`pwrctl doctor`** checks the setup: ppd's unit masked and stopped and `powerprofilesctl` present, `pwrd.service` enabled and running (or why it stopped, exit status 78 meaning the config), the `pwrd-notify` user unit, pwrd running the same build as pwrctl (`Version`), the three bus names owned by pwrd, detection, `CpuNotManaged`, `MaxTempNotManaged`, `LastError`, and the config file valid with its hash equal to `ConfigRevision`. It gathers facts, then judges them in a pure function. *Why systemd over D-Bus:* typed properties instead of parsing `systemctl` output, and an unprivileged caller may read them. *Why the hardware checks come from pwrd:* the DSDT and debugfs are root-only, and repeating pwrd's guards in pwrctl would be a second implementation that could disagree; with pwrd down, they are reported as skipped, not guessed. *Why compare builds:* after an upgrade the old pwrd keeps running until restarted, and its properties are those of the old build; rather than check property by property, a different build is a warning with the fix, and pwrd's checks are skipped. *Why Go's stamped version:* both binaries are built from one commit, which Go records without a build flag; a modified tree is marked "+dirty".
- **`pwrctl monitor`** prints a line for each change of pwrd's properties, worded with `SelectionCause`, and pwrd stopping or starting, through the same watcher as `pwrd-notify`. *Why not the journal:* pwrd's log lines would become an interface, and reading the system journal needs a group the user may not have; `journalctl -u pwrd` stays the complete record. *Why not an event signal:* it would need a bounded queue per client in the engine, for lines the properties already give. Changes closer together than a status publish can merge into one line, which a live view can afford.
- **Output is made safe for a terminal:** pwrctl replaces control characters (newline and tab aside), bidirectional-text controls and invalid UTF-8 in everything it prints. *Why:* a hold's reason and application id, and a caller's process name, are chosen by any client, so printed raw they could move the cursor or recolour the terminal. *Why at the writer, not per field:* every line is covered, including fields added later.

## Storage
- **Config:** `/etc/pwrd/pwrd.toml` holds the user's intent: mappings and rules.
  - **TOML**, decoded strictly with `github.com/pelletier/go-toml/v2` (`DisallowUnknownFields`), then parsed into typed values through `core.NewConfig`.
  - **Format** (`dist/pwrd.toml` is the annotated installed file): `version`, `battery_aware` and `remember_profile`, all required, then the tables of the CPU mapping (see Policy). The canonical form lists the tables in a fixed order: `default` first, then the profiles in firmware order, each followed by its source tables; a table with no settings is dropped, since it has no effect. *Why:* the common case stays short, and a setting that could never take effect is caught at validation instead of silently ignored.
  - **Format version 1 is kept**, although a new setting must be added to `[profiles.default]` before pwrd starts again. *Why:* no installed base needs a migration; the error says exactly what to add.
  - *Why TOML:* it's a human-facing config with an INI-like feel familiar from systemd, and it has comments and clear types. JSON has no comments and is noisy to hand-edit. YAML has implicit typing pitfalls.
  - `pwrctl config edit` submits TOML text. pwrd validates it and saves it **verbatim**, so comments survive that path. Granular API setters rewrite the file in canonical form, and comments are lost there, which the file header states.
  - The daemon rewrites the file only on API changes, using `ConfigurationDirectory=` plus `ReadWritePaths=` under `ProtectSystem=strict`.
  - **A file edited by hand since pwrd loaded it is never overwritten:** changing the config through the API then fails with `StaleRevision` until a restart loads the edit. *Why:* the file is the user's intent, and a client toggling `battery_aware` must not silently discard it. An edit landing between the check and the rename can still be lost; no editor takes a lock that would prevent it.
- **State:** `/var/lib/pwrd/state.toml` holds what the daemon learns: the remembered profile per source (`StateDirectory=`).
  - **TOML** too, through the same strict decoder. *Why:* one format, one decoding path, one set of tests. JSON's only advantage was needing no dependency, and the config already brings in the TOML library.
  - *Why split config from state:* the FHS separates configuration from runtime state, and it keeps your config free of daemon churn.
- Both files have a version field. The state file's absence means nothing remembered; the config file's stops the daemon.
- **Durable atomic writes:**
  1. write a temp file in the same directory (`O_EXCL`);
  2. fsync the file;
  3. rename it over the target;
  4. **fsync the directory.**
  - *Why the directory fsync:* the rename is a change to the directory. Without it, a crash right after a write can bring back the old file, even though the API already reported success. The write is still atomic either way; only durability is at stake.
  - An error at any step fails the API call. If only the directory fsync fails, the new file is already in place, so pwrd applies it and still reports the error. *Why:* a restart would load it; keeping the old config would contradict the file. Stale temp files are removed at startup.
  - It's one small helper in `internal/store`, tested with fault injection at every step and a kill -9 loop.
- **A missing or invalid config file stops the daemon at startup** with the error. *Why:* like sshd or nginx, running with settings other than the ones written would be silent misbehaviour; `pwrctl config edit` validates before saving, so this only happens after a hand edit. It exits with status 78 (`EX_CONFIG`), on which the unit doesn't restart it. A corrupt **state** file is logged and ignored, and replaced the next time a profile is remembered, since it only holds what pwrd re-learns.

## Logging
- `log/slog`, with `github.com/systemd/slog-journal` when stderr is the stream `JOURNAL_STREAM` names and a text handler otherwise. *Why compare:* a terminal's shell inherits the variable, and pwrd run by hand must log to the terminal. Structured fields cover drift, rejected writes, holds, edges and config revisions. *Why:* native journal priorities, and fields you can query with `journalctl`.

## Packaging and deployment
- **No cgo.** Every dependency is pure Go: godbus, x/sys (inotify, netlink), slog-journal, plain file reads and the stdlib. The Makefile builds with `CGO_ENABLED=0`, giving static binaries with no libc dependency. Only the `-race` test target enables cgo, because the race detector needs it on Linux. *Why:* releases don't depend on the system's C toolchain or libraries.
- PKGBUILD in `dist/arch/`, built by `make package` from the committed HEAD (a git clone), with makepkg's directories in `.build/`. It installs the binaries, `pwrd.service`, the `pwrd-notify.service` user unit (enabled by each user), `/etc/pwrd/pwrd.toml`, the bus policy and polkit files for our own name, the interface XML in `/usr/share/dbus-1/interfaces/`, and the pacman hook. *Why a clone:* the package is exactly a commit, and makepkg's unreadable `pkg/` directory stays out of the Go module tree.
- `pwrd.service` also has `Conflicts=power-profiles-daemon.service`. *Why:* starting either stops the other, on top of pwrd refusing to start while ppd owns its names. Masking ppd is therefore required, and comes before starting pwrd: unmasked, ppd is D-Bus activated as soon as a client (Noctalia) calls its name, and its start cancels pwrd's start job. A trial uses `systemctl mask --runtime`, which a reboot undoes.
- **The ppd package stays installed, with `power-profiles-daemon.service` masked.**
  - *Why:* it provides `powerprofilesctl`, which game-performance calls, plus the bus policy and polkit files for ppd's names that the mirror relies on.
  - Arch's tuned-ppd instead conflicts with ppd, ships those files itself and doesn't ship powerprofilesctl. That would break game-performance.
- **Hardening of `pwrd.service`.** *Why:* pwrd runs as root, so it gets exactly the access it needs.
  - **Writable, and nothing else** (static paths, so the unit needs no generator):
    - `/etc/pwrd`, `/var/lib/pwrd`;
    - `ReadWritePaths=/sys/devices/system/cpu/cpufreq`, which covers every policy directory including hotplugged CPUs, with `ReadOnlyPaths=/sys/devices/system/cpu/cpufreq/boost` to keep the global boost file out;
    - `ReadWritePaths=-/sys/class/platform-profile/platform-profile-0/profile`, the one handler's class file; the `-` ignores a missing one (*why:* pwrd's own error names the missing handler, where systemd's is an opaque namespace failure); systemd resolves the symlink to the device's file. pwrd reads, writes and watches only this file. *Why not the legacy `/sys/firmware/acpi/platform_profile`:* since Linux 6.14 it writes to every handler, so it refuses `custom` with `EINVAL`, a mode that only means something to one handler. pwrd requires exactly one handler at startup, which also keeps the `-0` index stable. *Why exactly one:* pwrd mirrors one firmware's rules; a second handler would be guesswork.
    - `ReadWritePaths=-` on `ryzen_smu`'s `smu_args` and `mp1_smu_cmd`, for `max_temp`. *Accepted:* they pass any SMU command, and systemd can only grant whole files; pwrd's code sends one. *Why not a separate service holding that access:* more parts than the risk is worth for now, and only the adapter would change if it came to that.
  - **Readable:** the rest of `/sys` (power_supply, DMI, the ACPI tables), `/sys/kernel/debug/ec`, `/usr`, and `/etc` for the bus and polkit configuration. `/home`, `/root`, `/run/user` are inaccessible (`ProtectHome=yes`); `/tmp` and `/dev` are private and empty (`PrivateTmp=yes`, `PrivateDevices=yes`).
  - **Capabilities: none** (`CapabilityBoundingSet=`, `NoNewPrivileges=yes`). pwrd keeps uid 0 only so it can write sysfs files that root owns, which needs no capability. That rules out module loading, raw I/O, ptrace, mounts, overriding file permissions, and more.
  - **Network:** only `AF_UNIX` (D-Bus, journal) and `AF_NETLINK` (uevents); `PrivateNetwork=yes` and `IPAddressDeny=any`.
  - **Kernel and system:** `ProtectKernelModules=yes`, `ProtectKernelLogs=yes`, `ProtectClock=yes`, `ProtectHostname=yes`, `ProtectControlGroups=yes`, `RestrictNamespaces=yes`, `RestrictRealtime=yes`, `LockPersonality=yes`, `MemoryDenyWriteExecute=yes`, `SystemCallFilter=@system-service`, `SystemCallArchitectures=native`.
  - `ProtectKernelTunables=yes` is on.
  - **Verified on 2026-12-23** with a transient unit using these exact settings: uid 0 with `CapEff=0`; policy files and the legacy profile writable; global boost, the class profile file, THP, `/proc/sys` and `/etc` blocked (the class file has since replaced the legacy one: `test/sandbox.sh` expects the class file writable and the legacy one blocked); EC and DSDT readable; `/home` hidden.
  - **Event delivery verified on 2026-12-23** under `PrivateNetwork=yes`, `RestrictAddressFamilies=AF_UNIX AF_NETLINK` and `IPAddressDeny=any`: profile inotify events from Fn+Q and kernel power_supply uevents from plugging and unplugging all arrived inside the sandbox.
  - `test/sandbox.sh` (`make test-integration`, as root) repeats this check with the sandbox settings read from `dist/pwrd.service`, and `systemd-analyze security pwrd` is the final review.
- `pwrd.service`, aligned with tuned-ppd:
  - `Type=dbus` with `BusName=io.github.malinges.Pwrd`;
  - `Before=multi-user.target display-manager.target`, so pwrd is up before the desktop starts. Only `io.github.malinges.Pwrd` is guaranteed by then: the ppd names follow the first reading, normally at once;
  - `WantedBy=multi-user.target`;
  - `Restart=on-failure` with `RestartSec=5s`, except on status 78. *Why:* with the default 100 ms, five failures use up systemd's start limit within a second, so a driver that loads late would leave pwrd down for good.
- **pacman hook on ppd upgrades:** it runs the introspection diff and the differential scenarios against the new ppd binary on a private bus, plus the real powerprofilesctl against pwrd. It warns and doesn't block. A skipped test is a warning too: ppd moving its binary must not pass for a match. The package ships the mirror's compiled tests (`go test -c ./internal/mirror`) as `/usr/lib/pwrd/ppd-compat.test`, and the hook runs `TestIntrospection`, `TestDifferential` and `TestPowerprofilesctl` from it as `nobody`. *Why:* the check is exactly the test suite, with no second copy of the scenarios; as `nobody`, ppd under test can't change the system even if a path escaped its fake sysfs. *Why:* any API change upstream is flagged automatically, so there's no manual code review on each release.

## Testing
1. Compatibility spec `docs/ppd-compat.md`: each rule cites its ppd 0.30 source line and has a test ID. The deviations are listed.
2. Core: table tests plus `pgregory.net/rapid` state-machine tests over random sequences of all inputs, with invariants checked after each step.
3. Engine: `testing/synctest` with fake ports, covering the debounce, the resync, startup order, coalescing and retry after a failure.
4. Adapters: a temp sysfs root with injected errors, the EC adapter run against 256-byte files built from the measured dumps (battery, USB-C 100 W and 94 W, refused 60 W, slim tip, both chargers) plus a missing file and a short read, golden uevent captures, a kill -9 test for the store, and `go test -fuzz` on the config, state file, uevent and EC parsers.
5. D-Bus on a private bus (`internal/bus/bustest` runs a dbus-daemon and a mock polkit): introspection against the committed contracts, every compat rule, errors and polkit.
6. Differential tests: identical scenarios against real ppd (pointed at a fake sysfs through its `UMOCKDEV_DIR` prefix, with its CPU drivers and actions blocked so it touches nothing else) and against pwrd, with the traces diffed. Any difference must be a documented deviation. The first run caught two real differences (property error names, polkit's reply shape), now fixed.
7. Port ppd's own API tests from `tests/integration_test.py` (holds, launch, powerprofilesctl, version, save) and run them in a container.
8. Real clients on the private bus: powerprofilesctl, game-performance, and Noctalia if its sd-bus honours `DBUS_SYSTEM_BUS_ADDRESS`.
9. Hardware checklist:
   - Fn+Q through every mode;
   - unplugging both chargers, including during a game hold;
   - suspend, restart and kill -9;
   - Noctalia cycling profiles on battery;
   - booting with each saved profile.
10. Soak with drift logging. Everything runs under `-race`, with branch coverage of the core close to 100%.

## Firmware model (measured 2026-12-23, Legion, lenovo-wmi-gamezone)
- **sysfs holds one *selected* mode.** The firmware runs that mode if the supplying charger allows it, and otherwise runs balanced. Measured:
  - unplugging in performance or custom turned the LED white while sysfs kept the old value;
  - replugging the slim-tip charger brought the selected mode back.
- **The firmware never writes the profile file itself.** Every value change comes from Fn+Q or from a writer. *Consequence:* any change pwrd observes is a manual choice, so no time window is needed to tell manual changes from firmware ones.
- **Writes are always accepted,** even for a mode the current source doesn't allow (rc 0, and the value reads back). *Consequence:* pwrd can't learn about restrictions from write errors. It has to derive the running mode itself.
- **Fn+Q:**
  - on a restricted source it toggles between balanced and low-power, and updates the selection;
  - on the slim-tip charger it cycles low-power → balanced → performance → whichever of custom and max-power was selected last, then back to low-power.
  - **It leaves no trace of its own** (measured 2026-12-24 with udevadm, inotify, the kernel log and evtest on the Ideapad extra buttons device): the platform-profile uevent and the inotify event are the same for Fn+Q, for a write to sysfs and for the notification the firmware sends on a charger change. The extra-buttons device stays silent; an NVRM line in the kernel log came on two presses of three, so it isn't a marker. The main keyboards would see the key, but reading them would mean opening `/dev/input` in pwrd, a keylogger's access, for a label. *Consequence:* `external` stays one cause.
- **No memory per source:** whatever is selected on battery is still selected after replug. In block 1, low-power stayed low-power.
- **Timings:**
  - `ADP0/online` changes about 300 ms before its uevent;
  - on every ADP0 change, the firmware sends a profile notification with the value unchanged;
  - USB-C sets its port online about 1 s before ADP0, after 5 uevents of PD negotiation (current_now 3 A → 5 A);
  - on USB-C unplug, the port goes offline about 200 ms before ADP0;
  - ppd reacts 2.0 s after every change.
- **USB-C restricts the firmware exactly like battery,** but UPower reports `OnBattery=false` on USB-C.
- **With both chargers plugged in, sysfs can't tell them apart, but the EC can.**
  - Plugging USB-C in next to the slim-tip charger: performance stays available.
  - Removing the slim-tip charger while USB-C stays in: `ADP0/online` drops to 0 for about 1.1 s, then returns to 1.
  - Re-adding the slim-tip charger: no sysfs value changes at all; only an `ONLINE=1` uevent is sent.
  - None of the ~9,000 readable sysfs attributes differ between the two (power_supply, typec, usb_power_delivery, firmware-attributes, hwmon, WMI, UCSI debugfs). That includes the firmware power limits (`lenovo-wmi-other-0` PPT and cTGP).
  - EC `ERAX` fields, as decoded from the DSDT and dumped through `ec_sys`, each stable across 3–5 dumps:
    - battery: `ADPT`=0, `ADPI`=0, `ACMO`=0, `APTS`=0, `PDTT`=0, byte 0x50 = 0;
    - USB-C only: `ADPT`=1, `ADPI`=1, `ACMO`=0, `APTS`=2, `PDTT`=0, byte 0x50 = 100;
    - slim tip only, or slim tip + USB-C: `ADPT`=1, `ADPI`=0, `ACMO`=1, `APTS`=0, `PDTT`=1, byte 0x50 = 245.
    - 60 W USB-C charger: PD negotiated 20 V/3 A (ucsi online), but the firmware refuses it. ADP0 stays offline, the battery discharges, and the laptop runs as on battery. EC: `ADPT`=0, `ADPI`=0, `ACMO`=0, **`APTS`=3**, `PDTT`=0, byte 0x50 = 0.
  - The firmware's own users of these fields:
    - the ideapad `GBMD` method sets bit 15 when `ADPI`=1 and bit 16 when `ADPI`=2 (`ADPI`=2 is still unknown, maybe a weak USB-C charger);
    - Lenovo "other" WMI (`GZFD.WMAE`, feature ID `0x03030000`) returns `APTS`/`PDTT`.
- **The firmware sets the CPU limits per mode and charger,** as measured in the SMU power table (`ryzen_smu`'s `pm_table`, version `0x540208`, readable without root). The table's layout is mapped in `docs/pm-table.md` of pwrmon, a separate investigation tool, not published yet; after a pause, its first read can return old data, so read twice, 20 ms apart.

  | Mode | Source | Fast | Slow | STAPM | Current | Tctl | dGPU limit |
  |---|---|---|---|---|---|---|---|
  | low-power | battery | 54 W | 45 W | 45 W | 60 A | 100 °C | 55 W |
  | low-power | USB-C, 65 W | 25 W | 25 W | 25 W | 40 A | 100 °C | not read |
  | low-power | USB-C, 100 W | 45 W | 40 W | 35 W | 55 A | 100 °C | 30 W |
  | low-power | slim tip | 75 W | 65 W | 55 W | 108 A | 100 °C | 40–60 W |
  | balanced | battery | 65 W | 60 W | 45 W | 70 A | 100 °C | 55 W |
  | balanced | USB-C, 65 W | 45 W | 40 W | 35 W | 55 A | 100 °C | not read |
  | balanced | USB-C, 94 W | 45 W | 40 W | 35 W | 55 A | 100 °C | not read |
  | balanced | USB-C, 100 W | 55 W | 50 W | 45 W | 60 A | 100 °C | 40 W |
  | balanced | slim tip | 102 W | 95 W | 80 W | 108 A | 100 °C | 90–105 W |
  | performance | slim tip | 145 W | 125 W | 105 W | 115 A | 100 °C | 100–115 W |
  | max-power | slim tip | 145 W | 125 W | 120 W | 118 A | 100 °C | 100–115 W |

  - The dGPU limit falls as the CPU draws more, on the slim tip at least. nvidia-powerd probably does it: without it the limit stayed at 50 W.
  - On USB-C the limits also follow `DGDF`, which depends on the mode too: with the 100 W charger it is 2 in balanced and 3 in low-power, with 65 W it is 3 and 4.
  - The `lenovo-wmi-other` PPT attributes are custom mode's settings, not the live limits. Max-power ignores them (measured 2026-12-24, all-core load): it peaked at 149 W, then held 100 °C at about 118–128 W.
- **What rewrites the limits** (traced 2026-12-25 and 26 with pwrmon, BIOS RLCN34WW; the DSDT sets every one through `SALB`):
  - **Every mode change and charger change rewrites all of them,** whether by Fn+Q or a write to the profile file. So does resume, while the system is still waking (`_WAK`, measured 2026-12-26). On USB-C, `_Q74` does it again within 1 s of a mode change, of plugging in and of unplugging.
  - **In balanced and performance, the EC rewrites slow and STAPM about every 11 s** (query `_QA0`), the first time 1 to 8 s after the mode change. In balanced it raises the DSDT's 85/70 W to 95/80 W, and at times goes back to 85/70 W; what decides isn't known.
  - **On battery, nvidia-powerd rewrites STAPM** every 1 to 5 s (45 W each time seen).
  - Between mode and charger changes, nothing was seen rewriting Tctl, fast or the current limit.
  - Queries `_Q30` and `_Q31` switch between two sets of limits with different STAPM values. A `_Q31` follows a slim-tip plug-in by 2.1 to 3 s (5 times, 2026-12-26), and rewrote every limit in 2 of them; other times they rewrote nothing. What else triggers them isn't known.
- **ryzenadj can set STAPM, fast, slow and Tctl on this chip.** In max-power all three power limits held for the minute watched. In balanced, slow and STAPM last until the next `_QA0`; a Tctl of 65 °C held for over an hour, through some 400 of them.
- The raw captures and dumps are in `testdata/raw/`, which is never committed (battery serials, the vendor DSDT); the committed fixtures are minimal ones derived from it.

## Open questions
To discuss: nothing here is decided, so none of it is to be implemented yet.
- **Setting the reported profile through ppd's API (C23).** Setting the profile that already runs does nothing, so choosing `balanced` on battery while `performance` is selected isn't remembered, and `performance` comes back on the slim tip. Keep it, as ppd 0.30 does, or make it the selection? ppd's development version makes it the selection, so its next release may force the choice.
- **A cap on holds.** Nothing limits how many holds a client can take. Is that worth guarding against, given that only the active local session may take one, and what should happen at the cap?
- **An override that no longer fits its mapping.** `core.Desired` panics, since validation should make it impossible. Should a daemon rather fall back to the configured settings and report an error? The panic exposes a broken invariant at once; the fallback keeps the CPU managed.

## Deferred
Ideas to discuss before any of them is implemented.
- **Frequency holds:** a program, such as a game, raises the frequency cap while it runs. First compare frame times with `pwrctl override max_freq=...`: without a clear gain, drop the idea. Rules proposed so far, all open:
  - the highest hold wins; a hold only raises the cap, never lowers it; low-power ignores holds; they survive Fn+Q;
  - `pwrctl run max_freq=4800000 -- <game>` takes the hold, never keeps the game from starting, and takes it again if pwrd restarts.
- Charger wattage reporting in pwrctl and the frontend. The data is already there as `AdapterWatts`.
- **Lowering the power limits** through the same SMU adapter as `max_temp`, if an experiment shows that they last (see pwrmon's README). The same conditions apply: check the table version, only lower, and keep the frequency cap as a safety net.
- Bind each (source, profile) pair to custom CPU and GPU power caps, and GPU temperature caps. Investigate first: max-power ignores the firmware-attribute caps (see the firmware model), only custom is known to honor them, and the firmware re-applies its own limits on every mode and charger change (see the firmware model).
- USB-C wattage tiers in the policy, CPU presets, granular pwrctl commands.
