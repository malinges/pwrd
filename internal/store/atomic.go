// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/malinges/pwrd/internal/engine"
)

// file is the part of *os.File a durable write uses.
type file interface {
	Name() string
	Write([]byte) (int, error)
	Chmod(fs.FileMode) error
	Sync() error
	Close() error
}

// fsOps is the filesystem as a durable write sees it. Tests inject faults
// through it; production uses osOps.
type fsOps interface {
	CreateTemp(dir, pattern string) (file, error)
	Rename(from, to string) error
	SyncDir(dir string) error
	Remove(name string) error
}

type osOps struct{}

func (osOps) CreateTemp(dir, pattern string) (file, error) { return os.CreateTemp(dir, pattern) }
func (osOps) Rename(from, to string) error                 { return os.Rename(from, to) }
func (osOps) Remove(name string) error                     { return os.Remove(name) }

func (osOps) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	return errors.Join(serr, cerr)
}

func tempPattern(path string) string { return "." + filepath.Base(path) + ".tmp-*" }

// writeFile replaces path with data durably: a temp file in the same
// directory (created with O_EXCL), fsync, rename over path, then fsync the
// directory, since the rename is a change to the directory and without that
// fsync a crash can bring back the old file after success was reported. A
// failure leaves path untouched and removes the temp file, except when only
// the last step fails: then data is in place, and the error is an
// engine.ErrNotDurable.
func writeFile(ops fsOps, path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	f, err := ops.CreateTemp(dir, tempPattern(path))
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			ops.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := ops.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename to %s: %w", path, err)
	}
	if err := ops.SyncDir(dir); err != nil {
		return fmt.Errorf("%w: fsync %s: %w", engine.ErrNotDurable, dir, err)
	}
	return nil
}

// removeStale deletes temp files a crash left next to path.
func removeStale(path string) error {
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), tempPattern(path)))
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range matches {
		if err := os.Remove(m); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
