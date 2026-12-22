Issue: #2980.

## Why

**Persona: site administrator.** A site administrator gives a team `namespace:manage-gates` and keeps `server:manage-groups` for a few people. An access limit that names a group holds for the members of that group, so only a person who may manage groups may save such a limit. The check of that rule runs only in the HTTP handler of the save route. A later save path that does not go through this handler would skip it. Also, when the access decision itself fails, the server answers 403 and audits the refusal with the reason "access limit names a group that the author cannot manage". The audit log then blames the author for an internal error.

The user path this change must make work:

1. **API.** A caller with `namespace:manage-gates` and without `server:manage-groups` saves an access limit that names a group: `PUT /api/dustpan/v1/namespaces/{namespace}/access-limits/{id}`.
2. **Answer.** The server answers 403 with the code `gate.limit-group-reach`, stores nothing and writes a denied audit entry.
3. **Internal error.** When the server cannot decide whether the caller may manage groups, it answers 503 with the code `gate.unavailable`, stores nothing and writes an audit entry with the outcome failure.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The caller may not manage groups | 403 `gate.limit-group-reach`: an access limit names a group that its author cannot manage. | Ask a holder of `server:manage-groups` to save the limit. |
| The server cannot decide | 503 `gate.unavailable`. | `curl "$SERVER/health/ready"`, then repeat the call. |

## What Changes

- `gate.ConfigServiceConfig` gets the NEW field `LimitGroups`, a function that decides whether the caller may name the groups of an access limit. `ConfigService.PutAccessLimit` takes the caller and calls it after the engine checks the text. With no function, each save of an access limit fails with `ErrUnavailable`: fail closed.
- `limitgroups.Reach` (NEW) is that function over the authorizer: a text with no group passes; a site administrator passes; a caller whom the decision allows `server:manage-groups` passes; a denied caller gets `ErrLimitGroupReach`; a failed decision gets `ErrUnavailable`; a text whose groups it cannot read gets `ErrLimitMembership`.
- The server wires `limitgroups.NewReach(authorizer)` into the config service.
- The handler keeps its own check as a defense-in-depth layer, with a comment. A failed decision now answers 503 and is audited by the audit wrapper of the route with the outcome failure, not as a refusal of the author.
- The field is a function, not a new interface type, so the SDK surface gets no new type.
- `docs/reference/gate-config-api.md` and `docs/guides/state-write-gates.md` name the 403 and the 503.

## What main already does

- `internal/api/server/gate_objects.go` (`checkLimitGroups`, `limitGroupReach`): the handler refuses a limit that names a group when the caller may not manage groups, and records a denial. A failed decision maps to `ErrLimitGroupReach`.
- `internal/api/server/gate_refusal.go` (`auditGateRefusal`): each refusal of a gate configuration write that the handler did not audit gets one audit entry, with the outcome failure for a 5xx answer.
- `pkg/gate/config_objects.go` (`PutAccessLimit`): the service checks the text with the engine and has no group check.

## ADR check

**ADR 250: defense in depth** (owner). "Each layer must stop the attack alone." Effect: the service, the adapter and the handler each check, each with its own hostile table. The handler check stays with a comment. Conflict: none.

**ADR 17: every feature has a REST API.** Effect: no route changes. Conflict: none.

## Open questions

none

Questions that were considered:

- Does the issue need the "structural authorization-and-refusal layer" first? No ADR or owner comment defines that layer. The check moves into the service that every save path calls, which is what the issue asks for.
- Does a restore that replays limits run the check? A restore writes the store directly, not through the service. The group guard (`limitgroups.Reader`) already fails closed for a limit that a restore writes. This change does not change the restore.
