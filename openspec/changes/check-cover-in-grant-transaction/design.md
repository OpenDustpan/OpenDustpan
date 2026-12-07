## Context

A grant is an act-as path. On main the reach check runs before the write transaction. This change keeps that check and adds a second cover check inside the write transaction of the grant. The check before the transaction stays as a defense-in-depth layer: it refuses a non-covering caller before the write takes any lock, and it does not rely on the check in the transaction. Removing it is a defect of the implementation.

The member add and the lock order of the other writers of a reach input are in the change check-reach-when-grant-membership, which depends on this change.

## Decisions

1. **Check inside the transaction.** Compute reach with the shared reach function. The grant compares cover before the write transaction, as on main, and again in the write transaction.
2. **Lock rule.** No new isolation level, no retry and no new error. The write of a grant keeps the locks that it takes on main, in this order: the shared write lock and the read of the installation state; the advisory lock of the scope @server (exclusive), which the writers of grants and revokes in internal/store/postgres/access.go already take; for a grant inside a namespace, the row of the namespace (the fence); then the cover reads, the write of the grant and the append of the audit entry, in the same transaction. A revoke takes the lock of the scope @server before its write, so a revoke that commits before the grant takes the lock is visible to the cover reads of the grant, and a revoke that starts after waits for the commit of the grant. PostgreSQL keeps READ COMMITTED: each statement takes a new snapshot, so the cover reads after the wait read the commit of the revoke. SQLite holds the write lock of the database for the transaction. The other writers of a reach input (collections, the lifecycle of a unit, namespace principals) take the lock in the change check-reach-when-grant-membership.

3. **Reads inside the transaction.** Each read of the check inside the transaction goes through the reads of the transaction: the principal of the caller, its subjects, the grants, the roles, the principals of a namespace, the units and the collections. The check touches no pool port of the service. A read through the pool sees no snapshot of the transaction, and on PostgreSQL it needs a second connection while the transaction holds the lock of the scope @server: concurrent delegation grants can then use all connections of the pool and wait until the context ends. A read that the reads of the transaction cannot answer returns an error and the grant is refused. No port is nil, because a nil port of units or collections makes the reach of the target smaller than it is.

   Serializable isolation is not used. A serializable transaction takes its snapshot at its first statement, which comes before the wait for the lock of the scope @server, so the cover reads after the wait see rows older than the commit that the writer waited for.

## Structure

An unexported coverProof type with a constructor that returns a value only when the caller reach covers the target reach. The grant takes this type, so no grant write path skips the check.

```go
// coverProof is the reach that a cover check approved. Only newCoverProof
// makes one, and only when the reach of the caller covers the reach of the
// target.
type coverProof struct {
	reach []HeldAction // the action and object pairs of the target, sorted
}

// newCoverProof returns a proof and no missing actions when holder covers
// target. It returns no proof and the actions of target that holder does
// not hold when it does not cover, and no proof and an error when the
// compare fails.
func newCoverProof(ctx context.Context, holder, target Reach) (*coverProof, []HeldAction, error)

// ApprovedReach returns a copy of the sorted action and object pairs that
// the proof approved.
func (p *coverProof) ApprovedReach() []HeldAction
```

`newCoverProof` is the only caller of `Reach.Missing` in the code of pkg/access that is not a test. `Service.missingReachActions` gets its result from it, so the check before the write transaction and the check inside it (which runs the same method on the copy of the service from `Service.within`) both get their result from the proof. A check that gets no proof refuses the grant. The proof has no exported field and no exported constructor, so code outside pkg/access cannot make one. The changes check-reach-when-grant-membership and store-approved-reach-of-grant use the proof and its `ApprovedReach`.

The store method CreateGrant keeps its signature on main: `CreateGrant(ctx, g Grant, fence, e, check GrantCheck) error`, with the grant as a value parameter. The cover check inside the transaction runs in the existing `GrantCheck` callback (pkg/access/access.go), which CreateGrant calls with the reads of its write transaction. No pointer to the grant is added, so no referrer of CreateGrant changes. This change adds no store column, no backup or restore change, no field on the grant and no e2e step. The change store-approved-reach-of-grant has them.


## Contract

Main has this interface since commit f321f4162 (pkg/access/check.go:21). Main adds `GetPrincipal`, `CollectionOf` and `UnitID` to the shape below. This change does not change it. The shape that version 3 of this change specified:

```go
// ReachReads is the reads of a write transaction that the reach needs.
type ReachReads interface {
	GrantReads
	GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) // principal.ErrNotFound
	ListNamespacePrincipals(ctx context.Context, ns namespace.Name, q principal.Query) ([]principal.Principal, int64, error)
	UnitObjects(ctx context.Context, ids []string) (map[string]identity.Object, error)
	CollectionID(ctx context.Context, collection identity.Object) (string, bool, error)
}
```

If the reach also needs the collection of a unit, the implementation answers it with UnitCollectionID of the grant reads. The grantReads type of each SQL store implements ReachReads, with a compile-time assertion. The interface of the grant reads does not change, so the fakes that implement it do not change. No sentinel error, no endpoint, no table and no output changes.

## Risks

- The reach function can differ between paths. One shared function and one proof type prevent it.
- A concurrent revoke can change reach between check and write. The check in the transaction under the lock of the scope @server prevents it, and a test covers it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store runs the `GrantCheck` in the write transaction and fails closed on its error. | Write through the adapter with a check that refuses. Expect refusal and no row. |
| service | The service builds the proof and refuses when cover fails. | Remove the check. The tests for a non-covering caller and for a revoke between the read and the write fail. |
| HTTP handler | The handler maps the sentinels to 403. | Send a refused grant. Expect 403. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of the grant check | added time of at most 50 | milliseconds at the 95th percentile | one grant on a principal with at most 100 grants |
| Write retries | 0 | retries | one grant write call, both adapters |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
  subgraph Client[Untrusted client]
    C[Caller with access token]
  end
  subgraph Server[Server process]
    H[HTTP handler]
    S[Service with cover proof]
  end
  subgraph Store[Database]
    D[(Grants, audit)]
  end
  C --> H
  H --> S
  S --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | boundary check | The handler validates the ID of the target with an allowlist. | Send a grant with a malformed target ID. Expect 400 and no row. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | encode or contain | The store uses placeholders only for every cover read. | Send a target ID with SQL text. Expect 400 and no row change. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | limit | The request body has a size limit. | Send an oversized grant body. Expect 413 and no row. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | authorize at point of use | The service builds the cover proof for the target at write time. | Send a grant from a non-covering caller. Expect 403 and no grant. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | fail closed | The store refuses a write whose check refuses, and writes no grant. | Write through the adapter with a refusing check. Expect refusal and no row. |
| Server process | T | A concurrent revoke changes reach between the check and the write. | encode or contain | The check reads and the write use the same transaction handle, so no read leaves the transaction. | Run a grant and a revoke at the same time. Expect the check to see the revoke or the grant to fail. |
| Server process | D | Concurrent grants hold the lock of the scope @server and wait for a pool connection that the other grants hold. | limit | The check inside the transaction reads only through the transaction and opens no pool connection. | Run the check with pool ports that fail the test when called. Expect the grant to pass or refuse with no pool call. |
| Server process | T | A concurrent revoke changes reach between the check and the write. | authorize at point of use | The service computes cover again inside the transaction, not from a value that the handler read. | Remove cover between the handler read and the write. Expect 403. |
