## Context

A break-glass account works when it holds an admin-role grant directly or through an active membership of a group that holds the grant (`internal/store/postgres/queries.sql:1964`). The change break-glass-floor-other-writes guards the revoke of a grant with NewBreakGlassWrite and Enforce. Two group writes end memberships and can lower the count: RemoveMember and DeleteGroup. This design adds the same check to them, with the one count function and the one sentinel, and adds no route.

## Decisions

1. **One rule, two guarded writes.** RemoveMember and DeleteGroup run the count inside their own transaction, before and after their own change. A write is refused when the count fell and the count after the write is below FloorWorkingPaths (2). A write that does not lower the count is never refused (Owner decision, 13 Nov 2026 (queue P19), item 17).
2. **The same entry point.** Each write builds a change with NewBreakGlassWrite (change break-glass-floor-other-writes) for each affected scope and calls Enforce (main) before and after its change, in its transaction. No second count code and no second sentinel exist.
3. **Only groups that can make an account work.** The write reads, in its transaction, the current grants of the group. It counts only for the scopes where the group holds the role site-administrator or account-administrator on the installation, or the role admin on a namespace, and only when a break-glass person is an active member of the group. For any other group the count does not run, so the cost of other writes is unchanged.
4. **Each affected scope.** A group can hold such grants in more than one scope. The write enforces the floor in each affected scope. A refusal in one scope refuses the whole write.
5. **Order with the site administrator check.** The write keeps guardSiteAdministrator of main. Both checks run in the same transaction. When both refuse, the store returns the error of guardSiteAdministrator first, as on main, so the existing answers do not change.
6. **Audit.** Each refusal writes a separate denied audit entry after the rollback, with the action of the route and the object of the write. The write is best effort: when it fails, the server writes a log line and counts the failure in the audit failure metric. The other break-glass refusals on the principal routes work the same way. A refusal changes no row of the write.
7. **Errors.** The adapters return the sentinel. The principal handlers already map it to 409 with principal.no-working-break-glass (`internal/api/server/principals.go:1384`). No mapping changes.
8. **Identity provider sync.** The sync path of the change let-group-trust-identity-provider keeps break-glass members, so this change adds no count to it.

## Contract

All names in this section are NEW unless the text says that main or the change break-glass-floor-other-writes has them.

```go
// pkg/principal: no new exported name.
// NewBreakGlassWrite (break-glass-floor-other-writes) and Enforce (main) are
// called by the adapters of DeleteGroup and RemoveMember.
```

- The port documentation of DeleteGroup and RemoveMember (pkg/principal/store.go) and the Store doc list ErrNoWorkingBreakGlass.
- HTTP: DELETE of a group and DELETE of a member answer 409 with the code principal.no-working-break-glass (main has the code and the mapping). No new route, action or code. No generated file changes.

## Structure

No new exported type. The conformance suite gets the cases of the guard in a NEW file, and each principal adapter (SQLite and PostgreSQL) calls the change in the transaction of its write.

## Risks

- A removal is refused and the administrator cannot remove a departed person from a group. The 409 text names the live count and the route that lists the accounts. The administrator adds an account or a direct grant first.
- A count in each group write makes these writes slower. Decision 3 limits the count to groups that can make a break-glass account work and have a break-glass member.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service checks the group change as on main and calls the store; the floor is in the store. | Call the service with a store that refuses with the sentinel. The service returns it unchanged. |
| store adapter | Each adapter counts in the transaction of its write and refuses below the floor. | Call each store method directly to lower the count below two. The store refuses and the rows are unchanged. |
| HTTP handler | The handlers keep their actions and map the sentinel to 409. | Send each write over HTTP to lower the count below two. The answer is 409 with principal.no-working-break-glass. |

## Diagrams

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/store/sqlite]
P2[internal/store/postgres]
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
| Client to server | E | A caller removes a member or deletes a group so that fewer than two working paths stay. | boundary check | The handler validates the ids and keeps its action. | Send a malformed group id and a malformed principal id. Both get 400 or 404 and the count is unchanged. |
| Client to server | E | A caller removes a member or deletes a group so that fewer than two working paths stay. | encode or contain | The stores use SQL placeholders only, and the ids are stable IDs. | Send an id with SQL text. The store matches no row. |
| Client to server | E | A caller removes a member or deletes a group so that fewer than two working paths stay. | limit | One write changes one membership or one group. | Send a list of ids in the path. The handler rejects it. |
| Client to server | E | A caller removes a member or deletes a group so that fewer than two working paths stay. | authorize at point of use | The service checks the group change of the caller, as on main. | Call the service with a caller that lacks the action. It refuses and the count is unchanged. |
| Client to server | E | A caller removes a member or deletes a group so that fewer than two working paths stay. | fail closed | A failed count denies the write and writes an audit entry. | Make the count fail. The write is denied. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | boundary check | The store reads the grants and the members of the group before it counts. | Remove a member from a group with no admin-role grant. The count does not run. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | encode or contain | The count reads rows of its own scope with placeholders. | Delete a group with the role admin on namespace A and check that the count of namespace B is unchanged. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | limit | The count runs in the write transaction under the lock that the grant writes take, so the database serializes the writes. | Remove two break-glass members from the admin group in parallel when three working accounts exist. One write is refused. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | authorize at point of use | Each adapter counts for each caller, whatever the service or handler did. | Call each store method directly. The store refuses. |
| Server to data | D | Two writes run in parallel and each one alone leaves two working paths, but together they leave fewer. | fail closed | A refusal rolls back the whole write. | Refuse a group deletion and read the group, its memberships and its grants. They are unchanged. |
| Client to server | R | A refused write leaves no record of who tried it. | boundary check | The handler sets the actor from the checked identity, never from the request. | Send a request with a forged actor header. The entry names the real caller. |
| Client to server | R | A refused write leaves no record of who tried it. | encode or contain | The audit writer removes CR and LF from each text field. | Send a reason with line breaks. The entry holds one line. |
| Client to server | R | A refused write leaves no record of who tried it. | limit | The entry has a size limit on its fields. | Send a very long reason. The entry is cut or refused and the data stays consistent. |
| Client to server | R | A refused write leaves no record of who tried it. | authorize at point of use | Only the guard path writes the refusal entry. | Read the entry of a refusal. It names the action and the object. |
| Client to server | R | A refused write leaves no record of who tried it. | fail closed | A failed audit write fails the whole write. | Fail the audit write. The write is not stored. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Removal of a member that leaves one working account | The count after the write is below two. | The caller adds an account or a direct grant, then removes. | The membership stays and the audit log records the refusal. |
| Deletion of a group that leaves one working account | The count after the write is below two. | The caller adds an account or a direct grant, then deletes. | The group, its memberships and its grants stay, and the audit log records the refusal. |
| Group write with a count that fails | The count returns an error. | The caller sends the write again. | The transaction rolls back and nothing changes. |
