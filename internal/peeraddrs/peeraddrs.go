// Package peeraddrs remembers where peers can be reached.
//
// Addresses arrive from three places: what a peer advertises, what it was
// last seen at, and what we dialled successfully. Keeping them in one place
// lets a node try to reach a peer it has never spoken to yet, which is what
// makes a mesh possible before there is any traffic to carry.
package peeraddrs

import (
	"encoding/json"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

const stateKey = "peer_addrs"

// Remember merges addresses for one peer. Empty and duplicate entries are
// dropped; the list is capped so a chatty peer cannot grow it without bound.
func Remember(st *store.Store, id identity.NodeID, addrs []string) {
	if len(addrs) == 0 {
		return
	}
	all := LoadAll(st)
	list := all[id.Raw()]
	seen := make(map[string]bool, len(list))
	for _, a := range list {
		seen[a] = true
	}
	for _, a := range addrs {
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		list = append(list, a)
	}
	const maxAddrs = 8
	if len(list) > maxAddrs {
		list = list[len(list)-maxAddrs:]
	}
	all[id.Raw()] = list
	body, err := json.Marshal(all)
	if err != nil {
		return
	}
	_ = st.SetState(stateKey, string(body))
}

// Load returns the remembered addresses for one peer.
func Load(st *store.Store, id identity.NodeID) []string {
	return LoadAll(st)[id.Raw()]
}

// LoadAll returns every remembered peer address.
func LoadAll(st *store.Store) map[string][]string {
	out := map[string][]string{}
	raw, _, _ := st.GetState(stateKey)
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}
