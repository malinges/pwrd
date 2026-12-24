// SPDX-License-Identifier: GPL-3.0-or-later

// Package tomlfile decodes pwrd's versioned TOML files strictly.
package tomlfile

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/pelletier/go-toml/v2"
)

// Decode decodes text into v, which needs a field for the "version" key.
// The version is checked first, so a file from a newer pwrd is reported as
// such and not for the keys it added. Unknown keys are errors.
func Decode(text []byte, version int, v any) error {
	var head struct {
		Version *int `toml:"version"`
	}
	if err := toml.Unmarshal(text, &head); err != nil {
		return err
	}
	if head.Version == nil {
		return errors.New("version: missing")
	}
	if *head.Version != version {
		return fmt.Errorf("version %d: only version %d is supported", *head.Version, version)
	}
	dec := toml.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if strict, ok := errors.AsType[*toml.StrictMissingError](err); ok {
		return fmt.Errorf("unknown keys:\n%s", strict.String())
	}
	return err
}
