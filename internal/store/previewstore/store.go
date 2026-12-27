// Package previewstore implements the protected port over fenced SQL transactions.
package previewstore

import (
	"context"
	"slices"

	"opendustpan.org/opendustpan/internal/ident"
	pe "opendustpan.org/opendustpan/internal/previewexemption"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Row is the common database representation.
type Row = pe.Row

// Tx reads and writes in the same transaction as the fence and audit entry.
type Tx interface {
	Bound(ctx context.Context, name namespace.Name, scope pe.Scope) bool
	Active(ctx context.Context, id, namespaceID string) bool
	Rows(ctx context.Context, scope pe.Scope) ([]Row, error)
	Insert(ctx context.Context, row Row) (int64, error)
	Revoke(ctx context.Context, row Row) (int64, error)
}

// Store runs each operation under its namespace fence. A nil entry means read.
type Store struct {
	Run func(context.Context, namespace.Fence, *audit.Entry, func(Tx) error) error
}

var _ pe.Store = Store{Run: nil}

func allowed(ctx context.Context, tx Tx, a pe.Access, s pe.Scope) bool {
	return s.WellFormed() && pe.Instant(a.At) && principal.ValidID(a.ActorID) && a.Check != nil &&
		a.Check(ctx) == nil &&
		tx.Bound(ctx, a.Fence.Namespace, s) &&
		tx.Active(ctx, a.ActorID, s.NamespaceID)
}

// List returns the entire validated scope or no data.
func (s Store) List(ctx context.Context, a pe.Access, scope pe.Scope) ([]pe.Grant, error) {
	var grants []pe.Grant
	err := s.Run(ctx, a.Fence, nil, func(tx Tx) error {
		if !allowed(ctx, tx, a, scope) {
			return pe.ErrUnavailable
		}
		rows, err := tx.Rows(ctx, scope)
		if err != nil {
			return pe.ErrUnavailable
		}
		for i := range rows {
			g, err := pe.Decode(rows[i], scope)
			if err != nil || g.Record.Created.After(a.At) {
				return pe.ErrUnavailable
			}
			grants = append(grants, g)
		}
		return nil
	})
	if err != nil {
		return nil, pe.ErrUnavailable
	}
	return grants, nil
}

// Create assigns a fresh identity and refuses to replace even a lapsed grant.
func (s Store) Create(ctx context.Context, a pe.Access, r pe.Record) (pe.Grant, error) {
	g := pe.Grant{ID: ident.NewID(pe.GrantPrefix), Record: r}
	if r.CreatorID != a.ActorID || !r.Created.Equal(a.At) || s.write(ctx, a, g, "create") != nil {
		return pe.Grant{}, pe.ErrUnavailable
	}
	return g, nil
}

// Revoke compares the full snapshot so delayed requests cannot revoke a replacement.
func (s Store) Revoke(ctx context.Context, a pe.Access, g pe.Grant) error {
	return s.write(ctx, a, g, "revoke")
}

func (s Store) write(ctx context.Context, a pe.Access, g pe.Grant, action string) error {
	row := pe.Encode(g)
	snapshot, err := pe.Decode(row, g.Record.Scope)
	if err != nil || snapshot != g || a.At.Before(g.Record.Created) {
		return pe.ErrUnavailable
	}
	// Keep the reason and policy identifiers in the protected audit record.
	// Only the grant ID joins the immutable snapshot to the namespace chain.
	var e audit.Entry
	e.At, e.Namespace, e.Subject = a.At, a.Fence.Namespace, a.ActorID
	e.Action, e.Object, e.ObjectID = "preview-exemption."+action, "preview-exemption", g.ID
	e.Kind, e.Channel, e.Outcome = audit.KindChange, audit.ChannelAPI, audit.OutcomeSuccess
	e.Reason = string(g.Record.Expiry)
	err = s.Run(ctx, a.Fence, &e, func(tx Tx) error {
		if !allowed(ctx, tx, a, g.Record.Scope) {
			return pe.ErrUnavailable
		}
		return mutate(ctx, tx, g, action, a.At.UnixMilli())
	})
	if err != nil {
		return pe.ErrUnavailable
	}
	return nil
}

func mutate(ctx context.Context, tx Tx, g pe.Grant, action string, at int64) error {
	row := pe.Encode(g)
	if action == "create" {
		if !tx.Active(ctx, row.PrincipalID, row.NamespaceID) {
			return pe.ErrUnavailable
		}
		return one(tx.Insert(ctx, row))
	}
	rows, err := tx.Rows(ctx, g.Record.Scope)
	if err != nil {
		return pe.ErrUnavailable
	}
	if !slices.Contains(rows, row) {
		return pe.ErrUnavailable
	}
	row.RevokedAtMs = at
	return one(tx.Revoke(ctx, row))
}

func one(n int64, err error) error {
	if err != nil || n != 1 {
		return pe.ErrUnavailable
	}
	return nil
}
