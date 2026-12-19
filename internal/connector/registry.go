// Package connector registers command trees and connection probes by name.
// Each built-in connector registers both factories during initialization.
package connector

import (
	"sort"

	"github.com/spf13/cobra"
)

// Factory builds the cobra command tree of a connector.
type Factory func() *cobra.Command

type registration struct {
	commands Factory
	probes   ProbeFactory
}

var factories = map[string]registration{}

// Register registers a connector. Registering the same name twice panics:
// it is a programming error and should surface during development.
func Register(name string, f Factory, probes ProbeFactory) {
	if _, dup := factories[name]; dup {
		panic("connector: duplicate registration " + name)
	}
	factories[name] = registration{f, probes}
}

// Names returns the names of all registered connectors, sorted.
func Names() []string {
	names := make([]string, 0, len(factories))
	for name := range factories {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Commands builds the command trees of all registered connectors,
// in the same order as Names().
func Commands() []*cobra.Command {
	names := Names()
	cmds := make([]*cobra.Command, 0, len(names))
	for _, name := range names {
		cmds = append(cmds, factories[name].commands())
	}
	return cmds
}
