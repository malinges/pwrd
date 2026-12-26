// SPDX-License-Identifier: GPL-3.0-or-later

// Package sysfs implements the platform profile sensor and writer, the CPU
// adapter and the CPU temperature limit on top of sysfs. Every path is relative to a root, "/" in
// production and a temporary directory in tests.
package sysfs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

// Root is a sysfs root directory.
type Root string

func (r Root) path(rel string) string { return filepath.Join(string(r), rel) }

// readValue reads a sysfs attribute and trims its trailing newline.
func (r Root) readValue(rel string) (string, error) {
	b, err := os.ReadFile(r.path(rel))
	if err != nil {
		return "", err
	}
	return string(bytes.TrimRight(b, "\n")), nil
}

// writeValue writes a sysfs attribute in one write(2), as sysfs requires.
// It opens the file like a shell redirection, minus O_CREAT: sysfs
// attributes always exist, and a missing one is an error, not something to
// create. O_TRUNC is a no-op on sysfs and keeps test roots of plain files
// faithful.
func (r Root) writeValue(rel, v string) error {
	f, err := os.OpenFile(r.path(rel), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, werr := f.Write([]byte(v))
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("write %q to %s: %w", v, rel, werr)
	}
	return cerr
}
