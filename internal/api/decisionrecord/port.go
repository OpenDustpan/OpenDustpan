// Package decisionrecord serves the routes of the decision records. A person
// whose state write a gate in error refused asks for a break-glass pass on
// POST /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass.
// The read routes are
// the namespace route GET /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}
// and the installation route GET /api/dustpan/v1/decision-records/{id}. A decision
// record is written once, at a decision point, and never changes after it, so the
// read routes never write.
//
// No caller of the read routes learns that a record exists, or that it does not: a
// record that the caller may not read, a missing record, a malformed ID and an
// unauthenticated call all answer the same 404 with the code gate.not-found.
package decisionrecord

import (
	"context"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Records is the persistence port of the decision record reads: the one method
// of the gate record store that the reads use. The gate record store satisfies
// it, so the service takes the store records without an adapter: the wiring
// passes the records of the gate store. The gate record store selects by ID
// and namespace with placeholders only, so an ID with SQL metacharacters
// reads no row.
type Records interface {
	// Get returns the record id of ns, or gate.ErrNotFound for an unknown
	// ID and for a record of another namespace. ns is audit.ServerScope
	// for a record of the installation.
	Get(ctx context.Context, ns namespace.Name, id gate.RecordID) (gate.Record, error)
}
