// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"io"
	"strings"
	"unicode"
)

// safeWriter replaces control characters other than newline and tab, the
// bidirectional-text controls, and invalid UTF-8 with U+FFFD, so the text
// that clients choose and pwrctl prints (a hold's reason, a process name)
// can't move the cursor, recolour the terminal or reorder what is shown.
// It expects whole characters in each write, as fmt gives.
type safeWriter struct{ w io.Writer }

func (s safeWriter) Write(p []byte) (int, error) {
	clean := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return unicode.ReplacementChar
		}
		return r
	}, string(p))
	if _, err := io.WriteString(s.w, clean); err != nil {
		return 0, err
	}
	return len(p), nil
}
