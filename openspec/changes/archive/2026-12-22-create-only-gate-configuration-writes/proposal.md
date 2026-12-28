---
version: 1
---

Issue: #1239.

## Why

**Persona: agent.** An agent, for example an as-code provider, creates a gate, an access limit, an approval rule or an approval default through the REST API. It must never replace an object that a person made. Today a `PUT` with no `If-Match` replaces a stored object, and the server does not read `If-None-Match`. So the agent can only read first and then write, and another write can come between the two.

The user path:

1. The agent sends `PUT .../gates/{id}` with `If-None-Match: *`.
2. The object does not exist: the server makes it and answers 200 with version 1.
3. The object exists: the server answers 412 with the code `gate.object-exists` and changes nothing.

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| 412 `gate.object-exists` | The object exists, and the request only makes a new one | `GET` of the same path, then a `PUT` with `If-Match` |
| 400 `request.if-none-match-invalid` | `If-None-Match` is not `*`, or the request has `If-Match` too | The same `PUT` with one of the two headers |

Evidence:

- The `PUT` replaces: (read only) `internal/api/server/gate_config.go`, function `expectedVersion`, returned the stored version when the request had no `If-Match`.
- No handler of a gate route read the header: `rg -n "If-None-Match" internal/api` on main gives no match in `internal/api/server`.
- The store can already refuse in the transaction of the write: `checkVersion` in (read only) `internal/store/gatestore/objects.go` returns `gate.ErrConflict` for version 0 of an object that exists. The conformance suite `gatetest` proves it for each adapter.

## What Changes

- A `PUT` of a gate, an access limit, an approval rule or an approval default takes `If-None-Match: *` at each scope level.
- The API description has the shared parameter `IfNoneMatch`. The generated Go and TypeScript clients have an option for it.
- A browser on an allowed origin can send the header: the preflight answer lists it.

Out of scope:

- The status of a stale `If-Match` on these routes. It stays 409 (ADR 355 decision 2). #1239 asks for 412, and the owner decides that.
- An `Idempotency-Key` on these routes. They do not take one, so a retry after a lost answer gets 412 for the object that the first request made. The caller reads the object to see it.
- The other `PUT` routes of #1239. The ownership rule routes are in the change `rest-routes-ownership-rules-create`.

## Usability

- A caller that sends no header sees no change.
- A script that gets 412 must look at the `errorCode` to know the reason. The code has its own name for that.

## ADR check

**ADR 355: Gate configuration paths and errors as shipped** (accepted by the project owner). Decision 2: "A gate configuration error that wraps `gate.ErrConflict` has the status 409 and the code `gate.version-conflict`. The stored version is not the version of `If-Match`." This change keeps that answer for each request with `If-Match` and for each request with no precondition. A create-only request has no `If-Match`, so it has its own answer. Changed by: none. No conflict.

**ADR 210: The tool-neutral API.** Its rule for versions says that an `If-Match` that "does not match answers 412 and changes nothing". The new answer uses the same status for a failed precondition. Current rule: this ADR, with ADR 247, 286. No conflict.

**ADR 270: Manage OpenDustpan as code** (current rule: this ADR). Decision 5 lists "create-only writes" as server work that comes first. Decision 6: "A create of an object that exists is refused and changes nothing." This change does that. No conflict.

## Open questions

Open questions: none. Considered: the status (412, #1239), the values that the header takes (only `*`, because a list of versions has no use for a write here), and both headers together (400, #1239).
