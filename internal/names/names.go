// Package names holds the operator-facing names for a node and its cluster.
//
// Names are display metadata, not identity: the node id and cluster id remain
// the things that are verified. Renaming must never change who you trust.
package names

import (
	"strconv"

	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// Names is what this node currently displays.
type Names struct {
	Node    string
	Cluster string
	// ClusterAt is when the cluster name was last set, used to settle which
	// name wins when two nodes disagree.
	ClusterAt int64
}

// Load reads the stored names.
func Load(st *store.Store) Names {
	var n Names
	if v, ok, _ := st.GetState(store.StateNodeName); ok {
		n.Node = v
	}
	if v, ok, _ := st.GetState(store.StateClusterName); ok {
		n.Cluster = v
	}
	if v, ok, _ := st.GetState(store.StateClusterNameAt); ok {
		n.ClusterAt, _ = strconv.ParseInt(v, 10, 64)
	}
	return n
}

// SaveNode stores the node name.
func SaveNode(st *store.Store, name string) error {
	return st.SetState(store.StateNodeName, name)
}

// SaveCluster stores the cluster name and marks when it was set.
func SaveCluster(st *store.Store, name string, at int64) error {
	if err := st.SetState(store.StateClusterName, name); err != nil {
		return err
	}
	return st.SetState(store.StateClusterNameAt, strconv.FormatInt(at, 10))
}

// AdoptCluster takes a cluster name learned from a peer, but only if it is
// newer than ours. Last writer wins; the timestamp keeps two nodes from
// flip-flopping between names.
func AdoptCluster(st *store.Store, name string, at int64) (bool, error) {
	if name == "" {
		return false, nil
	}
	cur := Load(st)
	if at <= cur.ClusterAt || name == cur.Cluster {
		return false, nil
	}
	return true, SaveCluster(st, name, at)
}
