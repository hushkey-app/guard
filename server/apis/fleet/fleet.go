// Package fleet holds the reader of the cloud accounts the endpoints reach.
//
// A leaf, for the same reason server/apis/prober is one: the generated table
// imports every endpoint package, so what they share lives below them all.
package fleet

import (
	"github.com/hushkey-app/guard/internal/fleet"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

var current *fleet.Reader

// Use wires the reader in. main.go calls it once, before api.Register.
func Use(r *fleet.Reader) { current = r }

// Get returns the reader, or nil when guard is running without one — a test
// server, say. Every method an endpoint calls on it answers nothing on a nil
// one, so nobody has to check.
func Get() *fleet.Reader { return current }

// Attach is one machine with what its cloud account says about it. Every
// endpoint that answers with a machine goes through this: the page puts the
// answer where the row was, and a row that lost its addresses to a save would
// have to wait for the next read to get them back.
func Attach(node model.Node) model.Node {
	nodes := []model.Node{node}
	current.Attach(nodes)
	return nodes[0]
}
