## Context

A grant and a member add are act-as paths. On main the reach check runs before the write transaction. This change keeps that check and adds a second cover check inside the write transaction. The check before the transaction stays as a defense-in-depth layer: it refuses a non-covering caller before the write takes any lock, and it does not rely on the check in the transaction. Removing it is a defect of the implementation.

The change check-cover-in-grant-transaction lands first. It adds the cover proof and the check in the write transaction of a grant. This change adds the same check to the member add, and makes every writer of a reach input take the lock of the scope @server.

## Decisions

1. **Check inside the transaction.** Compute reach with the shared reach function. The member add compares cover before the write transaction, as on main, and again in the write transaction, as the grant does after the change check-cover-in-grant-transaction.
2. **Lock rule.** No new isolation level, no retry and no new error. Each write of a grant, of a member add and of any other reach input runs in a transaction that takes the locks below in this order, and nothing takes them in another order, so no write can deadlock. One write skips a step and keeps the order: a revoke runs in `inControlTx` (through `inRevokingTx`), reads no installation state, and so takes lock 2 onward but not lock 1.
   1. The shared write lock and the read of the installation state (the first statement of every write transaction on main).
   2. The advisory lock of the scope @server (exclusive). Every write that changes a reach input takes it before its first write statement: the grants, the roles, the memberships, the principals and the groups of the installation, and the collections. The reach check reads the unit collection (the unit collection read of the reach function), so a collection membership and a grant on a collection are reach inputs. The writers in internal/store/postgres/access.go and internal/store/postgres/principals.go already take it. Ten writers do not: they run in `inFencedAuditedTx`, which takes the namespace row only. They are `DeleteCollection` (internal/store/postgres/collections.go:86, with its revokes at :322), `SetUnitCollection` (internal/store/postgres/collections.go:136), `purgeUnit` (internal/store/postgres/lifecycle.go:483, with `RevokeGrantsOnTarget` at :457 and the membership delete at :590), `RestoreStack` (internal/store/postgres/lifecycle.go:36) and `RestoreWorkspace` (internal/store/postgres/lifecycle.go:230), with the membership repair at :120 and :294; `CreateStackPlaced` (internal/store/postgres/postgres.go:454) and `CreateWorkspacePlaced` (internal/store/postgres/workspaces.go:55), which set the collection membership through `setUnitCollection`; `DeleteNamespacePrincipal` (internal/store/postgres/principals_namespace.go:72), which revokes grants and ends memberships through `endRecordTx`; and `CreateNamespacePrincipal` (internal/store/postgres/principals_namespace.go:22) and `UpdateNamespacePrincipal` (internal/store/postgres/principals_namespace.go:55), which write principals. Their signatures do not change. The rule has no exception: every writer of a reach input takes lock 2.

   The move keeps the audit entry. `inFencedAuditedTx` takes the entry by pointer and appends it after the writer function, and `DeleteCollection`, `RestoreStack`, `RestoreWorkspace` and the purge of a unit fill in the object ID and the changes inside that function. `inLockedFencedAuditedTx` takes the entry by value, so a direct swap drops these fields with no error. The change adds a pointer form, `inLockedFencedAuditedTxOf`, in internal/store/postgres/audit.go. It takes the same locks as `inLockedFencedAuditedTx` and appends the entry that the pointer holds after the writer function. Each moved writer whose function changes the entry uses it. The other six moved writers do not change the entry, and they may use either form. This change moves each to `inLockedFencedAuditedTx`, which takes lock 2 and then lock 3, the order that the grant writers use. `AddRemoval` writes the member removal counters only, not a membership, so it is not a reach input and stays as it is.
   3. For a grant inside a namespace, the row of the namespace (the fence), after lock 2.
   4. The cover reads, the write of the grant or of the membership, and the append of the audit entry, in the same transaction.

   PostgreSQL keeps READ COMMITTED. Each statement takes a new snapshot, so a writer that waited for lock 2 reads the commit of the writer that held it, and the audit sequence of the scope follows the commits. SQLite holds the write lock of the database for the transaction, so the same order holds. Both adapters run the same conformance cases.

   Serializable isolation is not used. A serializable transaction takes its snapshot at its first statement, which is lock 1 and comes before the wait for lock 2. After the wait, the cover reads see rows older than the commit that the writer waited for, the write conflicts with it and aborts, and the append of the audit entry reads a stale sequence and fails with a duplicate key (23505) on the audit entry. A retry cannot help while another writer commits during each wait. This is the failure of the first implementation of this change (the same rule as in the record of the host recovery and in the record of the gap-free sequences, which pin READ COMMITTED for the same reason).

   A write that waits for lock 2 ends with the error of its context when the context ends (the deadline of the request or the shutdown), stores nothing and appends no entry. No error of this change is new, and the HTTP answers are 403 and the existing ones.

## Store

The writers of collections, of the lifecycle of a unit and of namespace principals move to `inLockedFencedAuditedTx` or `inLockedFencedAuditedTxOf` in internal/store/postgres/collections.go, internal/store/postgres/lifecycle.go, internal/store/postgres/postgres.go, internal/store/postgres/workspaces.go and internal/store/postgres/principals_namespace.go (see decision 2). The conformance cases are in the NEW file pkg/store/storetest/cover_concurrent.go. The schema does not change.

## Structure

The member add uses the unexported coverProof type of the change check-cover-in-grant-transaction, so no write path skips the check. This change does not change the store method CreateGrant. This change adds no store column, no backup or restore change, no field on the grant and no e2e step. The change store-approved-reach-of-grant has them.

### Member add contract

On main, `MemberStore.AddMember(ctx, m Membership, e audit.Entry, more MemberAudit) error` (pkg/principal/store.go:175) has no check in its transaction. `Service.AddMember` (pkg/principal/service.go:598-670) checks the reach of the group before the transaction and calls the store at line 659. The postgres store (internal/store/postgres/principals.go:538-581) and the SQLite store (internal/store/sqlite/principals.go:610) insert with no cover read. The `MemberAudit` argument runs in the transaction, but it is for the audit changes only.

Decision: a required check callback on the store method, the same form as `GrantCheck` on `CreateGrant`. Two other forms were rejected. A check that runs through `MemberAudit` puts authorization into an audit hook, so a caller that passes nil for the audit also skips the check. A second, checked store method next to the unchanged one (rejected; no such method exists) keeps the unchecked method as a write path. With a required argument, the compiler finds every caller, and the store refuses a nil check, so no write path skips the check. These names are NEW and do not exist on main: the type `principal.MemberCheck` (pkg/principal/store.go), the port method `GroupReachCheck` of `principal.GroupReach` (pkg/principal/service.go) and the method `access.Service.GroupReachCheck` (pkg/access/service.go). Benchmark: the grant path of this code base (`GrantCheck`, pkg/access/access.go:611-620), and check-then-act in one transaction under the lock that every writer of the checked data takes.

pkg/access imports pkg/principal, so pkg/principal cannot name `access.GrantReads`. The port is:

```go
// MemberCheck is a rule that a member add runs in its own transaction,
// before the write changes anything. The store runs it after the write
// holds its locks and after it finds the group and the principal, and
// before the insert and the append of the audit entry. r reads in that
// transaction, as the reads of a GrantCheck do. The value r also
// implements access.GrantReads on the same transaction. An error refuses
// the write: the write changes nothing and returns that error.
type MemberCheck func(ctx context.Context, r GroupReads) error

// AddMember persists m. [errors as on main] It runs check as a MemberCheck
// runs. When check is nil, it returns ErrInvalid and writes nothing. When
// more is not nil, it runs more after check, in the same transaction, and
// adds the changes that more returns to e before it appends e. An error
// from check or from more refuses the write.
AddMember(ctx context.Context, m Membership, e audit.Entry, check MemberCheck, more MemberAudit) error
```

The order in the transaction is: the locks of design decision 2, the read of the group and the principal (`ErrNotFound`, `ErrManagedByDirectory`), `check`, `more`, the insert (`ErrAlreadyExists`), the append of the audit entry. Both stores give `check` the `grantReads` value of the transaction (`grantReads{q: q}`), which implements `access.GrantReads` and `principal.GroupReads` in both stores now (internal/store/sqlite/access.go:63-64, internal/store/postgres/access.go:60-61).

The check comes from pkg/access. The port `principal.GroupReach` (pkg/principal/service.go:31) gets a second method:

```go
// GroupReachCheck returns the MemberCheck that a member add to the group
// groupID, by caller, runs in its write: the check of CheckGroupReach,
// with the reads of the transaction.
GroupReachCheck(caller identity.Principal, groupID string) MemberCheck
```

The NEW method `access.Service.GroupReachCheck` (NEW: it does not exist on main) reads the grants of the group, their roles and the reach of each target through the existing scope helper of the access service (`Service.within`, pkg/access/check.go:218), as the existing grant check does (`grantCheck`, pkg/access/check.go:280), and builds the cover proof. When r does not give the grant reads of the access package, it refuses with an error that wraps the denied error of the identity package. The member add method of the principal service passes the check that the NEW port method `GroupReachCheck` (NEW) gives for the caller and the group. When the service has no group reach port, it passes a check that allows an administrator only, as the group reach check before the write does (pkg/principal/service.go:982). The check before the transaction stays.

`access.Service.GroupReachCheck` never returns a nil `MemberCheck`. For a group whose grants reach no service principal, it returns a check that reads the grants of the group through r and returns nil when they still reach none. A nil `MemberCheck` reaches the store only through a defect, and the store refuses it with `ErrInvalid`.

Scope of the signature change: the two stores, the member add method of the principal service (its signature does not change), the port `principal.GroupReach` and its implementers (the access service; the fakes `fakeReach` in pkg/principal/guard_test.go:60 and `allowAllReach` in internal/api/server/principals_test.go:1869), the fake stores (`memberAddSpy` in pkg/principal/agent_member_test.go:23, `memberStore` and `captureMemberStore` in pkg/principal/member_test.go:31 and :61), and every direct caller of the store method (tasks 2.2 and 3.2 name each file). A suite that adds a member through the store, not to test the check, passes an allow check that it declares in its own file. No package exports an allow-all check of the NEW type `MemberCheck` (NEW). The group claim path (the add method of the group-claims transaction, internal/store/postgres/group_claims.go:258 and internal/store/sqlite/group_claims.go:275) is a different method with no caller reach. It is not in the scope of this change.

## Risks

- The reach function can differ between paths. One shared function and one proof type prevent it.
- A concurrent write can change reach between check and write. The transaction rule prevents it and a test covers each case.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store checks the proof and the fence in the write transaction and fails closed. | Write through the adapter with a missing proof. Expect refusal and no row. |
| port adapter (member add) | `AddMember` refuses a nil `MemberCheck` with `ErrInvalid`, and runs the check before the insert in the write transaction. | Call `AddMember` with a nil check, and with a check that returns an error. Expect the error, no membership and no audit entry. |
| service | The service builds the proof and refuses when cover fails. | Remove the check. The tests for a non-covering caller and for concurrent writes fail. |
| HTTP handler | The handler maps the sentinels to 403. | Send a refused grant and a refused member add. Expect 403. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of the grant check | added time of at most 50 | milliseconds at the 95th percentile | one grant or member add on a principal with at most 100 grants |
| Write retries | 0 | retries | one write call of grant or member add, both adapters |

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
    D[(Grants, memberships, audit)]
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
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | fail closed | The store refuses a write with no proof and writes an audit entry. | Write through the adapter with no proof. Expect refusal and an audit entry. |
| Server process | T | A concurrent write changes reach between the check and the write. | boundary check | The service rejects a grant whose target or role is not in the current catalog before it opens the transaction. | Send a grant with an unknown role. Expect refusal before any write. |
| Server process | T | A concurrent write changes reach between the check and the write. | encode or contain | The check reads and the write use the same transaction handle, so no read leaves the transaction. | Run a grant and a revoke at the same time. Expect the check to see the revoke or the grant to fail. |
| Server process | T | A concurrent write changes reach between the check and the write. | limit | The check and the write run in one transaction that holds the advisory lock of the scope @server from before the cover reads to the commit. Each writer of a reach input takes that lock. | Run a concurrent grant and revoke on both adapters. Expect a refusal of the grant without cover. Remove the lock from one writer: the lock-wait test fails. |
| Server process | T | A concurrent write changes reach between the check and the write. | authorize at point of use | The service computes cover again inside the transaction, not from a value that the handler read. | Remove cover between the handler read and the write. Expect 403. |
| Server process | T | A concurrent write changes reach between the check and the write. | fail closed | A write that waits for the lock ends with the error of its context when the context ends. It stores no row and appends no entry. | Hold the lock on a second connection and run each writer with a short deadline. Expect the context error and no row. |
