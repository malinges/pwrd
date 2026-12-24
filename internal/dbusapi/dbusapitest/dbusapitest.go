// SPDX-License-Identifier: GPL-3.0-or-later

// Package dbusapitest checks served D-Bus objects against their contracts.
package dbusapitest

import (
	"encoding/xml"
	"reflect"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/malinges/pwrd/internal/dbusapi"
)

type node struct {
	Interfaces []iface `xml:"interface"`
}

type iface struct {
	Name       string   `xml:"name,attr"`
	Methods    []member `xml:"method"`
	Signals    []member `xml:"signal"`
	Properties []prop   `xml:"property"`
}

type member struct {
	Name string `xml:"name,attr"`
	Args []arg  `xml:"arg"`
}

type arg struct {
	Name      string `xml:"name,attr"`
	Type      string `xml:"type,attr"`
	Direction string `xml:"direction,attr"`
}

type prop struct {
	Name   string `xml:"name,attr"`
	Type   string `xml:"type,attr"`
	Access string `xml:"access,attr"`
}

func parse(t *testing.T, data string) node {
	t.Helper()
	var n node
	if err := xml.Unmarshal([]byte(data), &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// CheckServed checks that obj introspects as the named contract, and that
// the properties it serves are exactly the contract's, with their types.
func CheckServed(t *testing.T, obj dbus.BusObject, name string) {
	t.Helper()
	contracts := parse(t, "<node>"+dbusapi.InterfaceXML(name)+"</node>").Interfaces
	if len(contracts) != 1 || contracts[0].Name != name || len(contracts[0].Properties) == 0 {
		t.Fatalf("bad contract %s: %+v", name, contracts)
	}
	contract := contracts[0]

	var data string
	if err := obj.Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&data); err != nil {
		t.Fatal(err)
	}
	served := parse(t, data).Interfaces
	i := slices.IndexFunc(served, func(i iface) bool { return i.Name == name })
	if i < 0 || !reflect.DeepEqual(served[i], contract) {
		t.Errorf("%s: introspection differs from the contract", name)
	}

	var all map[string]dbus.Variant
	if err := obj.Call("org.freedesktop.DBus.Properties.GetAll", 0, name).Store(&all); err != nil {
		t.Fatal(err)
	}
	if len(all) != len(contract.Properties) {
		t.Errorf("%s serves %d properties, contract has %d", name, len(all), len(contract.Properties))
	}
	for _, p := range contract.Properties {
		if v, ok := all[p.Name]; !ok || v.Signature().String() != p.Type {
			t.Errorf("%s.%s: served %v, contract type %s", name, p.Name, v.Signature(), p.Type)
		}
	}
}
