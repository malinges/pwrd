// SPDX-License-Identifier: GPL-3.0-or-later

// Package dbusapi holds the introspection XML of every interface pwrd
// serves. The files are the contract; the daemon exports exactly these.
package dbusapi

import (
	"embed"
	"encoding/xml"
	"fmt"
	"regexp"
)

//go:embed *.xml
var files embed.FS

// Interface names.
const (
	Pwrd   = "io.github.malinges.Pwrd1"
	UPower = "org.freedesktop.UPower.PowerProfiles"
	Hadess = "net.hadess.PowerProfiles"
)

var ifaceElement = regexp.MustCompile(`(?s)<interface .*</interface>`)

// InterfaceXML returns the <interface> element of the named contract.
func InterfaceXML(name string) string {
	b, err := files.ReadFile(name + ".xml")
	if err != nil {
		panic(fmt.Sprintf("dbusapi: no contract for %s", name))
	}
	return ifaceElement.FindString(string(b))
}

const standard = `  <interface name="org.freedesktop.DBus.Properties">
    <method name="Get">
      <arg type="s" name="interface_name" direction="in"/>
      <arg type="s" name="property_name" direction="in"/>
      <arg type="v" name="value" direction="out"/>
    </method>
    <method name="GetAll">
      <arg type="s" name="interface_name" direction="in"/>
      <arg type="a{sv}" name="properties" direction="out"/>
    </method>
    <method name="Set">
      <arg type="s" name="interface_name" direction="in"/>
      <arg type="s" name="property_name" direction="in"/>
      <arg type="v" name="value" direction="in"/>
    </method>
    <signal name="PropertiesChanged">
      <arg type="s" name="interface_name"/>
      <arg type="a{sv}" name="changed_properties"/>
      <arg type="as" name="invalidated_properties"/>
    </signal>
  </interface>
  <interface name="org.freedesktop.DBus.Introspectable">
    <method name="Introspect">
      <arg type="s" name="xml_data" direction="out"/>
    </method>
  </interface>
  <interface name="org.freedesktop.DBus.Peer">
    <method name="Ping"/>
    <method name="GetMachineId">
      <arg type="s" name="machine_uuid" direction="out"/>
    </method>
  </interface>
`

// NodeXML is the introspection data of an object serving the named
// contract interface plus the standard ones.
func NodeXML(name string) string {
	return `<!DOCTYPE node PUBLIC "-//freedesktop//DTD D-BUS Object Introspection 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/introspect.dtd">
<node>
` + standard + "  " + InterfaceXML(name) + "\n</node>\n"
}

// Node is the parsed shape of introspection data, for comparing what an
// object exports with its contract.
type Node struct {
	Interfaces []Iface `xml:"interface"`
}

type Iface struct {
	Name       string   `xml:"name,attr"`
	Methods    []Member `xml:"method"`
	Signals    []Member `xml:"signal"`
	Properties []Prop   `xml:"property"`
}

type Member struct {
	Name string `xml:"name,attr"`
	Args []Arg  `xml:"arg"`
}

type Arg struct {
	Name      string `xml:"name,attr"`
	Type      string `xml:"type,attr"`
	Direction string `xml:"direction,attr"`
}

type Prop struct {
	Name   string `xml:"name,attr"`
	Type   string `xml:"type,attr"`
	Access string `xml:"access,attr"`
}

// Parse parses introspection XML.
func Parse(data string) (Node, error) {
	var n Node
	err := xml.Unmarshal([]byte(data), &n)
	return n, err
}

// Contract returns the parsed contract interface.
func Contract(name string) Iface {
	n, err := Parse("<node>" + InterfaceXML(name) + "</node>")
	if err != nil || len(n.Interfaces) != 1 {
		panic(fmt.Sprintf("dbusapi: bad contract %s: %v", name, err))
	}
	return n.Interfaces[0]
}
