## Context

The change keep-two-working-break-glass adds the count function and the set type for disable, delete and restore. Two other writes could lower the count: the revoke of an access grant and the removal of a passkey. This design adds the check to the revoke, with the one count function and the one sentinel, and adds no new route. The passkey removal cannot lower the count on main (decision 5).

## Decisions

1. **One rule, one guarded write.** The revoke runs the count function inside its own transaction, after its own change. It is refused when the count fell and the count after the write is below FloorWorkingPaths (2). A write that does not lower the count is never refused (Owner decision, 13 Nov 2026 (queue P19), item 17).
2. **The same entry point.** The write builds a change with the NEW constructor NewBreakGlassWrite (see "Contract") and calls Enforce of pkg/principal before and after its own change, in its transaction, as the swap does. Enforce applies requireFloor, the rule of the change keep-two-working-break-glass. No second count code and no second sentinel exist. The sentinel is ErrNoWorkingBreakGlass and the code is principal.no-working-break-glass.
3. **Count before and after.** The write reads the count before its change and after it, in the same transaction. A write whose after-count is not lower than its before-count passes. This keeps recovery possible below the floor.
4. **Only the grants that make an account work.** For RevokeGrant the write reads the grant first. If the grant is the grant that makes a break-glass account work (the role admin on the namespace on the hosted service, the site administrator grant on a self-hosted installation), the count runs. For any other grant the count does not run, so the cost of other revokes is unchanged.
5. **No count in RemovePasskey (lead, 2026-12-06).** A break-glass account works only with at least one live passkey (suspended_at_ms = 0). RemovePasskey on main calls leavesLive (`internal/store/passkeystore/passkeystore.go:413`, :567), which refuses with mfa.ErrLastCredential each removal that leaves the person with no live passkey. A removal of a non-last live passkey keeps the account working, and a removal of a suspended passkey changes nothing. So no removal that main allows lowers the count, and a count there could never refuse or be tested. The change adds no count. A regression case in pkg/store/storetest/break_glass_other_writes.go removes the last live passkey of a break-glass account when exactly two working accounts exist, and asserts both mfa.ErrLastCredential and an unchanged working count. The case fails if leavesLive stops refusing. Changed by the lead on 2026-12-06: before, this decision put the count in RemovePasskey.
6. **IP allowlist: no guard.** The guard does not count network reach (ADR 403 decision 4). A write of an IP allowlist runs no count, and this change adds no code to it. The count function does not read the lists. The change `ip-allowlists-namespace-key` adds the key `ipAllowlist.namespace` and holds the test of this rule (lead, 2026-12-06). Its doc comment in pkg/principal/breakglass_count.go loses the text that says an installation-level list must join the count.
7. **Audit.** Each refusal writes an audit entry in the same transaction as the check, with the action of the route and the object of the write. A refusal changes no row of the write.
8. **Errors.** The adapters return the sentinel. The HTTP code maps it next to ErrLastSiteAdministrator in internal/api/server/access.go and answers 409. The passkey handler keeps the mapping of main: ErrLastCredential gives 409 with local-user.last-credential.

## Contract

All names in this section are NEW unless the text says that main has them.

```go
// pkg/principal (NEW unexported interface writeReader, NEW constructor NewBreakGlassWrite)
type writeReader interface {
	// CountWorkingInScope (NEW) returns the count of the working break-glass
	// accounts of the scope ns, read in the transaction of the write.
	// An empty ns is the installation.
	CountWorkingInScope(ctx context.Context, ns namespace.Name) (int64, error)
}

// NewBreakGlassWrite (NEW) returns the change of one write that can lower the
// count. The adapter calls Enforce (main) with it before and after its write.
func NewBreakGlassWrite(r writeReader, ns namespace.Name) *BreakGlassChange
```

- Enforce (main) on the second call applies requireFloor (main): it returns ErrNoWorkingBreakGlass (main) when the after-count is lower than the before-count and below FloorWorkingPaths (main, 2). A nil reader returns ErrBreakGlassUnavailable (main).
- The port documentation of RevokeGrant (pkg/access) lists ErrNoWorkingBreakGlass. The documentation of RemovePasskey (pkg/mfa) does not change.
- HTTP: the revoke-grant route answers 409 with the code principal.no-working-break-glass (main has the code). The route table declares 2xx answers only, and each route has one `default` error answer. The error code list of the API description already holds the code, so no generated file changes (lead, 2026-12-06). No new route, action or code.

## Structure

No new exported type. The conformance suite gets the cases of the guard and the passkey regression case, and each access adapter calls the set of the change keep-two-working-break-glass in the transaction of its write. RevokeGrant has two adapters (SQLite and PostgreSQL). Each adapter calls the one count function.

## Risks

- A revoke is refused and the administrator cannot remove a departed person. The 409 text names the live count and the route that lists the accounts. The administrator adds an account first, then revokes.
- A count that runs in every revoke makes revokes slower. Decision 4 limits the count to the grants that make a break-glass account work.
- An IP allowlist can leave every break-glass person outside while the guard passes. The guide for break-glass accounts says so and names host recovery as the way out.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The access handler calls its store directly, so the revoke has no service layer. The passkey service is not changed. | None for the guard. |
| store adapter | Each adapter counts in the transaction of its write and refuses below the floor. | Call each store method directly to lower the count below two. The store refuses and the row is unchanged. |
| HTTP handler | The handlers keep their actions and the fresh step, and map the sentinel to 409. | Send each write over HTTP to lower the count below two. The answer is 409 with principal.no-working-break-glass. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/access]
P2[pkg/mfa]
P4[pkg/principal]
P1 --> P4
P2 --> P4
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Guard latency | 100 | milliseconds, 99th percentile added to a guarded write | each guarded write on one installation with up to 50 break-glass accounts |
| Count accuracy | 0 | commits that leave fewer than two working paths after a write that lowers the count | each guarded write under parallel load in the conformance suite |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
 subgraph Client[Untrusted client]
 A[Administrator]
 end
 subgraph Server[Server trust boundary]
 H[HTTP handler]
 S[Service]
 end
 subgraph Data[Data trust boundary]
 D[(SQL store)]
 end
 A --> H
 H --> S
 S --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Client to server | E | A caller revokes a grant so that fewer than two working paths stay. | boundary check | The handler validates the id and the body and keeps its action and fresh step. | Send a malformed grant id and a malformed passkey id. Both get 400 or 404 and the count is unchanged. |
| Client to server | E | A caller revokes a grant so that fewer than two working paths stay. | encode or contain | The stores use SQL placeholders only, and the ids are stable IDs. | Send an id with SQL text. The store matches no row. |
| Client to server | E | A caller revokes a grant so that fewer than two working paths stay. | limit | One write changes one grant. | Send a list of ids in the id field. The handler rejects it. |
| Client to server | E | A caller revokes a grant so that fewer than two working paths stay. | authorize at point of use | Each write checks its own action on its own object, as on main. | Call the service with an actor that lacks the action. It refuses and the count is unchanged. |
| Client to server | E | A caller revokes a grant so that fewer than two working paths stay. | fail closed | A failed count denies the write and writes an audit entry. | Make the count fail. The write is denied. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | boundary check | The store reads the grant or the person before it counts. | Revoke a grant that does not belong to a break-glass account. The count does not run. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | encode or contain | The count reads rows of its own scope with placeholders. | Revoke in namespace A and check that the count of namespace B is unchanged. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | limit | The count runs in the write transaction, so the database serializes the two writes on the rows. | Revoke the grants of two break-glass accounts in parallel when three working accounts exist. One write is refused. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | authorize at point of use | Each adapter counts for each caller, whatever the service or handler did. | Call each store method directly. The store refuses. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | fail closed | A refusal rolls back the whole write. | Refuse a revoke and read the grant. It is unchanged. |
| Client to server | R | A refused write leaves no record of who tried it. | boundary check | The handler sets the actor from the checked identity, never from the body. | Send a body with a forged actor. The entry names the real caller. |
| Client to server | R | A refused write leaves no record of who tried it. | encode or contain | The audit writer removes CR and LF from each text field. | Send a reason with line breaks. The entry holds one line. |
| Client to server | R | A refused write leaves no record of who tried it. | limit | The entry has a size limit on its fields. | Send a very long reason. The entry is cut or refused and the data stays consistent. |
| Client to server | R | A refused write leaves no record of who tried it. | authorize at point of use | Only the guard path writes the refusal entry. | Read the entry of a refusal. It names the action and the object. |
| Client to server | R | A refused write leaves no record of who tried it. | fail closed | A failed audit write fails the whole write. | Fail the audit write. The write is not stored. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Revoke of a grant that leaves one working account | The count after the write is below two. | The caller adds an account, then revokes. | The grant stays and the audit log records the refusal. |
| Removal of the last live passkey of a break-glass account | ErrLastCredential (main), before any count. | The caller adds a passkey first, then removes the old one. | The passkey stays and the working count is unchanged. |
| Revoke with a count that fails | The count returns an error. | The caller sends the write again. | The transaction rolls back and the grant stays. |
