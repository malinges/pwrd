// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"strings"
	"testing"
)

func TestSafeWriter(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\n":         "plain\ttext\n",
		"é, 日本, 🔋":              "é, 日本, 🔋",
		"\x1b[31mred\x07":       "\ufffd[31mred\ufffd",
		"over\rwrite\b":         "over\ufffdwrite\ufffd",
		"c1 \u009b2J":           "c1 \ufffd2J",
		"bidi \u202eoll\u2066x": "bidi \ufffdoll\ufffdx",
		"bad \xff utf-8":        "bad \ufffd utf-8",
	} {
		var b strings.Builder
		n, err := safeWriter{&b}.Write([]byte(in))
		if err != nil || n != len(in) || b.String() != want {
			t.Errorf("%q: wrote %q (%d, %v), want %q", in, b.String(), n, err, want)
		}
	}
}
