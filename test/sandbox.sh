#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Checks the sandbox of dist/pwrd.service on this machine: runs a transient
# unit with the unit's own sandbox settings and probes what it can read and
# write. Every write puts back the value just read, so nothing changes.
# Needs root: run "pkexec test/sandbox.sh" or "make test-integration".
set -eu
unit=$(dirname "$0")/../dist/pwrd.service

# Every [Service] setting except the ones that start the daemon or create
# its directories. /etc/pwrd may not exist yet; systemd creates it for the
# real unit, so here a missing one is ignored.
props=$(sed -n '/^\[Service\]/,/^\[/p' "$unit" | grep -E '^[A-Za-z]+=' |
	grep -vE '^(Type|BusName|ExecStart|Restart[A-Za-z]*|ConfigurationDirectory|StateDirectory)=' |
	sed 's|^ReadWritePaths=/etc/pwrd$|ReadWritePaths=-/etc/pwrd|')

set --
while IFS= read -r p; do set -- "$@" -p "$p"; done <<EOF_PROPS
$props
EOF_PROPS

exec systemd-run --wait --pipe --collect --quiet "$@" /bin/sh -s <<'EOF_CHECK'
fail=0
expect() { # $1 = want, $2 = got, $3 = label
	if [ "$1" = "$2" ]; then echo "ok    $3: $2"; else echo "FAIL  $3: $2, want $1"; fail=1; fi
}
try_write() {
	v=$(cat "$1" 2>/dev/null) || { echo unreadable; return; }
	if (printf '%s\n' "$v" > "$1") 2>/dev/null; then echo writable; else echo blocked; fi
}
# Opens for writing but writes nothing: any write to these can reach the SMU.
openable() { if (: >> "$1") 2>/dev/null; then echo writable; else echo blocked; fi; }
readable() { head -c 1 "$1" >/dev/null 2>&1 && echo readable || echo unreadable; }

expect 0 "$(id -u)" "uid"
expect 0000000000000000 "$(sed -n 's/^CapEff:\t//p' /proc/self/status)" "effective capabilities"
for p in /sys/devices/system/cpu/cpufreq/policy*; do
	expect writable "$(try_write "$p/scaling_governor")" "$(basename "$p") governor"
done
expect writable "$(try_write /sys/devices/system/cpu/cpufreq/policy0/energy_performance_preference)" "policy0 EPP"
expect writable "$(try_write /sys/devices/system/cpu/cpufreq/policy0/boost)" "policy0 boost"
expect writable "$(try_write /sys/class/platform-profile/platform-profile-0/profile)" "class platform profile"
expect blocked "$(try_write /sys/devices/system/cpu/cpufreq/boost)" "global boost"
expect blocked "$(try_write /sys/firmware/acpi/platform_profile)" "legacy platform profile"
expect blocked "$(try_write /sys/kernel/mm/transparent_hugepage/enabled)" "THP"
expect blocked "$(try_write /proc/sys/vm/swappiness)" "sysctl"
smu=/sys/kernel/ryzen_smu_drv
if [ -d "$smu" ]; then
	for f in smu_args mp1_smu_cmd; do expect writable "$(openable "$smu/$f")" "ryzen_smu $f"; done
	for f in smn rsmu_cmd hsmp_smu_cmd; do expect blocked "$(openable "$smu/$f")" "ryzen_smu $f"; done
	expect readable "$(readable "$smu/pm_table")" "ryzen_smu pm_table"
else
	echo "skip  ryzen_smu: not loaded"
fi
expect readable "$(readable /sys/kernel/debug/ec/ec0/io)" "EC (needs ec_sys loaded)"
expect readable "$(readable /sys/firmware/acpi/tables/DSDT)" "DSDT"
expect readable "$(readable /sys/class/power_supply/ADP0/online)" "power_supply"
if touch /etc/pwrd-sandbox-test 2>/dev/null; then rm -f /etc/pwrd-sandbox-test; expect blocked writable "/etc"; else expect blocked blocked "/etc"; fi
if ls /home >/dev/null 2>&1; then expect hidden visible "/home"; else expect hidden hidden "/home"; fi
exit $fail
EOF_CHECK
