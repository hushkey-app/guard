package cluster

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Topology answers "what runs where": the instances grouped under the machine
// their telemetry says served them, and the ones nothing could place.
//
// The join is on hosts found in the telemetry, never on names. It is therefore
// incomplete by design — a background worker with no HTTP surface has no host
// to match — and the unplaced instances are returned rather than hidden.
var Topology = api.Define(api.Spec[api.None, api.None, model.ClusterTopology]{
	Name: "Cluster Topology",
	Handler: func(r *api.Request[api.None, api.None]) (model.ClusterTopology, error) {
		topology, err := store.Get().ClusterTopology()
		if err != nil {
			return model.ClusterTopology{}, err
		}
		// Copied before it is written on. The store hands every caller the same
		// map for half a minute, machines and all.
		groups := make([]model.ClusterGroup, len(topology.Groups))
		copy(groups, topology.Groups)
		for at := range groups {
			if groups[at].Node != nil {
				node := fleet.Attach(*groups[at].Node)
				groups[at].Node = &node
			}
		}
		topology.Groups = groups
		return topology, nil
	},
})
