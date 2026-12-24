# ppd compatibility contract

pwrd serves the power-profiles-daemon (ppd) 0.30 D-Bus API as a translation layer over its own model. This file is the contract for that mirror: every rule cites the ppd source it comes from and names the test that checks it. Anything pwrd does differently is listed under [Deviations](#deviations), and nowhere else.

Sources are ppd tag `0.30`: `daemon` is `src/power-profiles-daemon.c`, `platform` is `src/ppd-driver-platform-profile.c`, `amd` is `src/ppd-driver-amd-pstate.c`, `tests` is `tests/integration_test.py`. Test IDs name Go tests in `internal/mirror` unless stated otherwise.

## Vocabulary

- **ppd profile:** `power-saver`, `balanced` or `performance`, the only names on the ppd API.
- **Platform profile:** one of the five firmware modes (`low-power`, `balanced`, `performance`, `max-power`, `custom`).
- **Written profile:** the value pwrd keeps in the platform profile file: the hold profile while a hold exists, the manual selection otherwise.
- **Running profile:** what the firmware actually runs: the written profile if the current power source allows it, balanced otherwise (design, "Observed state and edges").

Translation in both directions:

| ppd | platform |
|---|---|
| `power-saver` | `low-power` |
| `balanced` | `balanced` |
| `performance` | `performance` |

`max-power` and `custom` translate to `performance` on the way out (deviation D1). They are never produced on the way in.

## Names and objects

| ID | Rule | ppd source | Test |
|---|---|---|---|
| C01 | The modern interface `org.freedesktop.UPower.PowerProfiles` is served at `/org/freedesktop/UPower/PowerProfiles` on the bus name of the same name. | daemon:28-30, 1152 | `TestIntrospection` |
| C02 | The legacy interface `net.hadess.PowerProfiles` is served at `/net/hadess/PowerProfiles` on the bus name of the same name. | daemon:32-34, 1160 | `TestIntrospection` |
| C03 | Both objects export exactly the members in `internal/dbusapi/*.xml`, taken from a running ppd 0.30. The legacy interface has no `SetActionEnabled`, `ActionsInfo` or `BatteryAware`. | introspection | `TestIntrospection` |
| C05 | An unknown method fails with `org.freedesktop.DBus.Error.UnknownMethod`. | daemon:1092-1096 | `TestUnknownMethod` |

## Properties

| ID | Rule | ppd source | Test |
|---|---|---|---|
| C10 | `ActiveProfile` is the ppd translation of the running profile. | daemon:203-207 | `TestActiveProfile` |
| C11 | `PerformanceInhibited` is always the empty string (deprecated in ppd). | daemon:950-951 | `TestConstantProperties` |
| C12 | `PerformanceDegraded` is the empty string. ppd only sets it from `dytc_lapmode` (ThinkPad) or intel_pstate, which this hardware lacks. | daemon:209-231, platform:165-180 | `TestConstantProperties` |
| C13 | `Profiles` has one `a{sv}` per available profile, in the order power-saver, balanced, performance. Each has `Profile`, `CpuDriver` = `amd_pstate`, `PlatformDriver` = `platform_profile` and `Driver` = `multiple`, as ppd reports with both drivers loaded. | daemon:233-281 | `TestProfiles` |
| C14 | `Actions` (as) and `ActionsInfo` (aa{sv}) are empty: pwrd implements no ppd actions. | daemon:283-326 | `TestConstantProperties` |
| C15 | `ActiveProfileHolds` has one `a{sv}` per hold with `ApplicationId`, `Profile` and `Reason`, in ppd vocabulary. | daemon:329-354 | `TestHoldRelease` |
| C16 | `Version` is `0.30`, the ppd API version the mirror clones. | daemon:967-968 | `TestConstantProperties` |
| C17 | `BatteryAware` (modern only) is the config's `battery_aware`. | daemon:959-960 | `TestBatteryAware` |
| C18 | Every change emits `org.freedesktop.DBus.Properties.PropertiesChanged` on **both** objects, each with its own interface name, carrying the new values and no invalidated names. | daemon:356-434 | `TestPropertiesChangedBothObjects` |
| C19 | `Get` or `Set` of an undeclared property fails with `org.freedesktop.DBus.Error.InvalidArgs` and changes nothing. GDBus rejects it against the introspection data before ppd's handler runs, so daemon:969-971 is unreachable. | GDBus; tests:581 | `TestInvalidProperty`, `TestDifferential` |
| C1A | `Set` of a read-only property fails with `InvalidArgs` and changes nothing. | GDBus | `TestInvalidProperty`, `TestDifferential` |

## Setting the profile

| ID | Rule | ppd source | Test |
|---|---|---|---|
| C20 | Setting `ActiveProfile` checks polkit action `org.freedesktop.UPower.PowerProfiles.switch-profile` first; a refusal fails with `org.freedesktop.DBus.Error.AccessDenied` and changes nothing. | daemon:988-995, 905-933; tests:2371 | `TestNotAllowedProfile` |
| C21 | An unknown profile name fails with `org.freedesktop.DBus.Error.Failed` ("Invalid profile name"). | daemon:670-675 | `TestSetInvalidProfile` |
| C22 | A profile not in `Profiles` fails with `org.freedesktop.DBus.Error.Failed` ("Cannot switch to unavailable profile"). | daemon:676-680 | `TestSetUnavailableProfile` |
| C23 | Setting the current profile succeeds and does nothing: holds stay, the selection stays. Profiles compare by ppd name, as the current source runs them, so setting `performance` keeps a selected `custom` or `max-power`, and setting `balanced` on battery keeps a selected `performance`. | daemon:682-683 | `TestSetSameProfileKeepsHolds`, `TestSetReportedProfile`, `TestDifferential` |
| C24 | Otherwise all holds are released (each gets `ProfileReleased`), the profile becomes the manual selection, and `ActiveProfile` and `ActiveProfileHolds` change. | daemon:688-697; tests:2061-2071 | `TestSetReleasesHolds` |

## Holds

| ID | Rule | ppd source | Test |
|---|---|---|---|
| C30 | `HoldProfile` checks polkit action `.hold-profile`; a refusal fails with `AccessDenied` and adds no hold. | daemon:1057-1066; tests:2396 | `TestNotAllowedHold` |
| C31 | Only `performance` and `power-saver` can be held; anything else fails with `org.freedesktop.DBus.Error.InvalidArgs`. | daemon:847-853 | `TestHoldInvalidProfile` |
| C32 | Holding a profile not in `Profiles` fails with `InvalidArgs`. | daemon:854-859 | `TestHoldUnavailable` |
| C33 | The cookie is a non-zero `u`, unique among live holds. ppd uses the GDBus name-watch ID; pwrd uses a counter. | daemon:870-874 | `TestHoldRelease` |
| C34 | The effective hold is power-saver if any power-saver hold exists, otherwise performance. While any hold exists, it is the written profile. | daemon:702-720, 877-884; tests:2250 | `TestHoldPriority` |
| C35 | `ReleaseProfile` of an unknown cookie fails with `InvalidArgs`. It needs no polkit check and any client may release any cookie, as in ppd. | daemon:889-903 | `TestReleaseUnknown` |
| C36 | Releasing a hold sends `ProfileReleased(cookie)` as a unicast signal to the holder, from the object and interface the hold was taken on. | daemon:612-625 | `TestHoldRelease` |
| C37 | When the last hold goes, the written profile returns to the manual selection. | daemon:783-787; tests:2073-2111 | `TestHoldRelease` |
| C38 | A hold is released when its holder's unique bus name vanishes. | daemon:801-831, 870; tests:2196 | `TestVanishingHold` |
| C39 | Holds are not persisted: a restart starts with none, and the profile written for a hold is never remembered. | daemon:605-607; tests:2316 | `TestHoldIsNotRemembered` (engine) |

## BatteryAware and actions

| ID | Rule | ppd source | Test |
|---|---|---|---|
| C40 | Setting `BatteryAware` checks polkit action `.configure-battery-aware`; refusal fails with `AccessDenied`. | daemon:998-1006 | `TestBatteryAware` |
| C41 | Setting it to its current value fails with `org.freedesktop.DBus.Error.Failed` ("battery_aware is already set to"). | daemon:644-651 | `TestBatteryAware` |
| C42 | Changing it releases all holds, because ppd restarts its drivers. | daemon:657, 1478-1524 | `TestBatteryAwareReleasesHolds` |
| C43 | When false, CPU settings ignore the power source (ppd stops listening to UPower). | daemon:1727-1731 | core `TestBatteryAwareOffIgnoresSourceTables` |
| C44 | `SetActionEnabled` on the legacy interface fails with `UnknownMethod`. | daemon:1072-1077 | `TestSetActionEnabledLegacy` |
| C45 | `SetActionEnabled` on the modern interface checks `.configure-action`, then fails with `InvalidArgs` ("No such action"), since no action exists. | daemon:1079-1091, 1014-1035; tests:2135 | `TestSetActionEnabledUnknown` |

Every row marked `TestDifferential` is also checked against the real ppd 0.30 binary: the test runs ppd on a private bus with its sysfs redirected through `UMOCKDEV_DIR`, runs one scenario against it and against pwrd's mirror, and requires identical traces.

## Deviations

| ID | Deviation | Why |
|---|---|---|
| D1 | `max-power` and `custom` are reported as `performance`. ppd maps `custom` to "unset" and ignores the change (platform:84-85). | ppd's vocabulary can't express them; `performance` is the nearest mode, and ignoring the change would leave clients showing a stale profile. |
| D2 | `Profiles` only lists what the current power source allows: all three on the slim-tip charger, `power-saver` and `balanced` on battery and USB-C. `ActiveProfile` is the running profile, which is therefore always listed. | The firmware runs balanced on a restricted source whatever is selected. Clients such as game-performance then skip the hold instead of holding a mode that won't run. tuned-ppd does the same. |
| D3 | External changes (Fn+Q) show up at once. ppd adds a 2 s delay through its file monitor's change coalescing. | pwrd watches the file with inotify directly. |
| D4 | A manual change outside the API (Fn+Q) releases all holds. ppd keeps them dormant and drops the user's choice when the holder exits. | One consistent rule: any manual choice releases holds (design, "Holds"). |
| D5 | `PropertiesChanged` on the modern object carries `Actions` as `as`, its declared type. ppd sends the `ActionsInfo` value (`aa{sv}`) under the `Actions` name there (daemon:391-394), which contradicts its own introspection. | A signal must match the declared property type; clients that cache properties would otherwise store a value of the wrong type. |
| D6 | A call on an interface the object doesn't have fails with `org.freedesktop.DBus.Error.UnknownInterface`; GDBus answers `UnknownMethod`. | godbus dispatches by interface first and has no hook to change the error; the standard name is the more precise one, and no client depends on it. |
| D7 | The last profile is remembered per power source, and restored when that source returns or pwrd starts (unless `remember_profile` is off). ppd saves one profile for all sources (daemon:451-452) and doesn't change it when the source changes. | The firmware runs different modes on each source, so one saved profile can't fit them all (design, "Policy"). |
