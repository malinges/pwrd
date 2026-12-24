// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"fmt"

	"github.com/godbus/dbus/v5"
)

// degradedDetection explains each fallback reason that means something is
// wrong on the supported laptop. dmi-mismatch isn't one: on another model,
// fallback detection is the normal mode.
var degradedDetection = map[string]string{
	"dsdt-changed":        "The BIOS changed, so the embedded controller's charger fields need checking again.",
	"module-not-loaded":   "The ec_sys module isn't loaded (modprobe@ec_sys.service).",
	"debugfs-unavailable": "debugfs isn't mounted, so the embedded controller can't be read.",
	"lockdown":            "Kernel lockdown blocks reading the embedded controller.",
	"read-error":          "The embedded controller can't be read.",
}

// DetectionDegraded explains why charger detection is degraded, and false if
// it isn't.
func DetectionDegraded(props map[string]dbus.Variant) (string, bool) {
	if Prop[string](props, "PowerSourceDetection") != "fallback" {
		return "", false
	}
	reason := Prop[string](props, "PowerSourceDetectionReason")
	if reason == "dmi-mismatch" {
		return "", false
	}
	why, ok := degradedDetection[reason]
	if !ok {
		why = fmt.Sprintf("Detection fell back to sysfs (%s).", reason)
	}
	return why + " " + fallbackCost, true
}

// fallbackCost is what fallback detection costs on the supported laptop.
const fallbackCost = "pwrd can't tell USB-C alone from USB-C with the slim-tip charger, so its CPU settings may not match the mode the firmware runs."
