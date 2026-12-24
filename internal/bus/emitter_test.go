// SPDX-License-Identifier: GPL-3.0-or-later

package bus

import (
	"errors"
	"reflect"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Each signal carries what differs from the values last sent; a change
// whose signal failed goes out with the next one.
func TestEmitter(t *testing.T) {
	var got []map[string]dbus.Variant
	var fail error
	e := &Emitter{sent: map[string]any{"A": 1, "B": "x"}, send: func(changed map[string]dbus.Variant) error {
		if fail != nil {
			return fail
		}
		got = append(got, changed)
		return nil
	}}
	steps := []struct {
		name   string
		values map[string]any
		fail   error
		want   map[string]dbus.Variant // nil: nothing sent
	}{
		{"unchanged", map[string]any{"A": 1, "B": "x"}, nil, nil},
		{"one changes", map[string]any{"A": 2, "B": "x"}, nil, map[string]dbus.Variant{"A": dbus.MakeVariant(2)}},
		{"send fails", map[string]any{"A": 2, "B": "y"}, errors.New("closed"), nil},
		{"next carries both", map[string]any{"A": 3, "B": "y"}, nil,
			map[string]dbus.Variant{"A": dbus.MakeVariant(3), "B": dbus.MakeVariant("y")}},
		{"new property", map[string]any{"A": 3, "B": "y", "C": []string{}}, nil, map[string]dbus.Variant{"C": dbus.MakeVariant([]string{})}},
	}
	for _, step := range steps {
		got, fail = nil, step.fail
		err := e.Emit(step.values)
		if !errors.Is(err, step.fail) {
			t.Errorf("%s: err %v, want %v", step.name, err, step.fail)
		}
		var sent map[string]dbus.Variant
		if len(got) == 1 {
			sent = got[0]
		}
		if len(got) > 1 || !reflect.DeepEqual(sent, step.want) {
			t.Errorf("%s: sent %v, want %v", step.name, got, step.want)
		}
	}
}
