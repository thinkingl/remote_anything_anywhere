// Package node ties the pieces of a running node together: identity, storage,
// the instance lock, and the cluster it belongs to.
//
// Constructing a Node is the only supported way to bring one up. Nothing in
// this package reaches for a global: the data root comes from the caller, so
// several nodes (and tests) can coexist in one process.
package node

import (
	"errors"
	"fmt"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
	"github.com/thinkingl/remote_anything_anywhere/internal/lockfile"
	"github.com/thinkingl/remote_anything_anywhere/internal/paths"
	"github.com/thinkingl/remote_anything_anywhere/internal/store"
)

// Options controls how a Node is opened.
type Options struct {
	// CreateIdentity generates and saves an identity when none exists.
	CreateIdentity bool
}

// Node is a running instance's state.
type Node struct {
	ID        *identity.Identity
	ClusterID string
	Layout    paths.Layout
	Store     *store.Store

	lock *lockfile.Lock
}

// Open takes the instance lock, loads or creates the identity, opens storage,
// and makes sure the cluster has a genesis event.
func Open(layout paths.Layout, opts Options) (*Node, error) {
	if err := paths.EnsureLayout(layout); err != nil {
		return nil, err
	}

	lock, err := lockfile.Acquire(layout.LockFile)
	if err != nil {
		return nil, err
	}

	id, err := openIdentity(layout, opts.CreateIdentity)
	if err != nil {
		lock.Close()
		return nil, err
	}

	db, err := store.Open(layout.DBFile)
	if err != nil {
		lock.Close()
		return nil, err
	}

	n := &Node{
		ID:        id,
		ClusterID: identity.DeriveClusterID(id.Public),
		Layout:    layout,
		Store:     db,
		lock:      lock,
	}

	if err := n.ensureGenesis(); err != nil {
		db.Close()
		lock.Close()
		return nil, err
	}
	return n, nil
}

func openIdentity(layout paths.Layout, create bool) (*identity.Identity, error) {
	if create {
		id, _, err := identity.LoadOrCreate(layout.DataRoot)
		if err != nil {
			return nil, err
		}
		return id, nil
	}
	id, err := identity.Load(layout.DataRoot)
	if err != nil {
		return nil, fmt.Errorf("%w\nhint: run `raa init` first", err)
	}
	return id, nil
}

// ensureGenesis appends the founding event exactly once.
func (n *Node) ensureGenesis() error {
	events, err := n.Store.ListClusterEvents(n.ClusterID)
	if err != nil {
		return err
	}
	if len(events) > 0 {
		return nil
	}
	genesis, err := store.NewGenesis(n.ID)
	if err != nil {
		return err
	}
	if err := n.Store.AppendClusterEvent(genesis); err != nil {
		return err
	}
	_, err = n.Store.AppendAudit(store.AuditEntry{
		Actor:  n.ID.ID.Raw(),
		Target: n.ClusterID,
		Action: "cluster.genesis",
		Result: "ok",
	})
	return err
}

// Audit records one event, ignoring the returned entry. Auditing a successful
// action must not itself be able to fail the action, so errors are only
// surfaced when the caller asks for them.
func (n *Node) Audit(actor, target, action, result, detail string) error {
	_, err := n.Store.AppendAudit(store.AuditEntry{
		Actor:  actor,
		Target: target,
		Action: action,
		Result: result,
		Detail: detail,
	})
	return err
}

// Close releases the database and the instance lock.
func (n *Node) Close() error {
	var errs []error
	if n.Store != nil {
		errs = append(errs, n.Store.Close())
	}
	if n.lock != nil {
		errs = append(errs, n.lock.Close())
	}
	return errors.Join(errs...)
}
