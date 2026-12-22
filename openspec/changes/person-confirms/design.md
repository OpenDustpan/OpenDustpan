## Context

Confirmation stays an act of a person. The change order package is on main (`pkg/changeorder`), and the confirm route is not (2026-12-21). ADR 406 (owner, 2026-12-05) decides the state `draft`, the action, the two steps, the audit read and the errors. This design holds the points that ADR 344, ADR 354, ADR 385, ADR 406 and RFC 121 settle.

## Decisions

1. **Only a person confirms.** A request of an agent gets 403 `access.denied` and is written as a denial entry (ADR 344 decision 2, ADR 299 decision 35, ADR 406).
2. **The proposer is the person.** The draft stores the stable ID of the person. Four-eyes counts the person as the author, and a later end of the Dusty session or of the approval does not change it (RFC 121 decision 26, ADR 362 decision 1).
3. **A fresh step follows the setting.** The handler, the service and the store read one effective value of `freshAuthEnabled` (ADR 385 decision 2). An access token never gives the step.
4. **The audit entry comes first.** The confirmation entry is written in the same transaction as the confirm, so no apply entry can come before it.
5. **The confirm moves the state** (ADR 406, D2-1). The confirm moves a change order from `draft` to the first state of a change order in one transaction. Only a change order in the state `draft` can be confirmed.
6. **One action, and the reach on each unit** (ADR 406, D2-2). The confirm needs `changeorder:confirm` on the namespace. The service also checks the reach of the person on each unit of the change order, at the point of use. A missing reach on one unit refuses the whole confirm.
7. **Two steps** (ADR 406, D2-4). The confirm writes its own entry. An approval is a separate act with its own entry. A confirm never counts as an approval.
7a. **A confirmer who is not the author may approve** (owner, 2026-12-05). The owner decided: "A person who confirms a Dusty draft may also approve the change order. Confirm and approve are separate steps, each with its audit entry. Turn the skipped row into an explicit test." The confirm does not make the confirmer an author. Under `authorMayApprove` false, such a confirmer confirms and then approves. Both succeed, and each step writes its own audit entry.
8. **The draft outlives the session** (ADR 406, D2-3). The confirm does not read the state of the Dusty session or of the approval. The author stays the person of the session.
9. **Fail closed on the audit write** (ADR 406, D2-6). When the confirmation entry cannot be written, the transaction rolls back, the change order stays in the state `draft`, and the server answers 503 with the NEW code `audit.entry-write-unavailable`.
10. **The audit read filters on the object** (ADR 406, D2-5). `GET /api/audit/entries` gets the NEW query parameter `objectID`. The route keeps its authorization on the namespace. The value is checked against the ID format at the boundary, and a value that is not valid is refused, not changed.
11. **The `objectID` filter is a parameter of a new store query, not a field of `audit.Page`.** `audit.Page` keeps its two fields `Size` and `Before`, so the keyed `audit.Page{` literals (421 lines on main on 2026-12-21) stay as they are. `audit.Store.List` keeps its signature, so its 36 implementations and fakes stay as they are. pkg/audit/audit.go gets a NEW small port, next to `EntryReader`:

   ```go
   // ObjectLister reads the entries of one object of a scope.
   type ObjectLister interface {
   	// ListObject answers one page of the entries of ns whose ObjectID is
   	// objectID, newest first. ns can be ServerScope. It returns
   	// ErrInvalidPage for a page that Normalized refuses, and
   	// ErrInvalidFilter for an objectID that is not a valid ID.
   	ListObject(ctx context.Context, ns namespace.Name, objectID string, page Page) (Listing, error)
   }
   ```

   - `ErrInvalidFilter` is a NEW sentinel of pkg/audit. The ID format check is the NEW function `audit.CheckObjectID`: 1 to 128 (`audit.MaxObjectIDLen`) ASCII letters, digits, `-`, `_` and `.`, and not `-` or `.` first. The entries hold the IDs of many object kinds with many prefixes, so the check names no prefix. `ListObject` checks `objectID` again with the same ID format check as the handler. Defense in depth: the handler checks the value too; this check stays so that a new caller of the port cannot skip it.
   - Adapters: `(*Store).ListObject` in internal/store/postgres/audit.go and internal/store/sqlite/audit.go, with the NEW query `ListAuditEntriesOfObjectBefore` in internal/store/postgres/queries.sql and internal/store/sqlite/queries.sql (placeholders only, `WHERE namespace = ? AND object_id = ? AND sequence < ? ORDER BY sequence DESC LIMIT ?`). The NEW index `audit_entries_ns_object` on `(namespace, object_id, sequence DESC)` goes in its name-order place in the baseline of each dialect, internal/store/postgres/migrations/0168_baseline.sql and internal/store/sqlite/migrations/0168_baseline.sql. `make generate` writes `internal/db`.
   - Conformance: `audittest.Store` in pkg/audit/audittest/audittest.go gets `audit.ObjectLister`. Only the two SQL stores run `audittest.Run`, so no other store changes. A NEW file pkg/audit/audittest/object.go holds the rows.
   - SDK surface: `dustpan.AccessStorePorts` in pkg/dustpan/builtin_store_handle.go gets `audit.ObjectLister` through the embedded `auditStorePorts`, so a built-in store always has it and the SDK surface check gets no new finding. internal/tools/sdksurface/baseline.txt loses the lines of `audit.Listing` and `audit.Page`.
   - Handler: `auditapi.Config` in internal/api/audit/audit.go gets the NEW field `ObjectLister audit.ObjectLister`. Nil answers 501 for a request with `objectID`, as `EntryReader` does for the read of one entry. The answer has the NEW code `audit.object-list-unavailable`, because the meaning of `audit.entry-read-unavailable` is the read of one entry, and a code never changes its meaning. `listEntries` calls `ListObject` when the request has `objectID`, and `List` when it has none. `newAuditHandler` in pkg/dustpan/dustpan.go gets the lister from the namespace store as it gets the `EntryReader`. The keyed `auditapi.Config{` literals that get the field: e2e/coverage_audit.go (1, nil), internal/api/audit/audit_test.go (3), internal/api/audit/entry_test.go (3), internal/api/audit/export_handler_test.go (1), internal/api/audit/server_authorizer_test.go (1) and pkg/dustpan/dustpan.go (1). (lead-approved 2026-12-07)

## Structure

The confirm check is built only by a constructor that needs the author, the confirmer and the approval rule. No other code path builds a valid check.

## Contract

- Action: `changeorder:confirm` on the namespace (ADR 406), plus the reach of the person on each unit.
- State: `draft` to the first state of a change order. The change order package defines the states after `draft`.
- Route: the confirm route comes with the change order package. This change adds its handler rules.
- Audit read: `GET /api/audit/entries?objectID=<id>` (NEW query parameter). A value that is not valid, an empty value, two values and a query that the server cannot parse get 400 `request.invalid-query`. An entry holds an object ID of at most 512 bytes (`audit.MaxEntryObjectIDLen`), so the index row always fits. The route is not in the API description, so only the list of codes changes there.
- Errors: 403 `access.denied` for an agent confirmer, a missing action or a missing reach on a unit. 403 `mfa.fresh-step-required` when the setting is on and no fresh step exists. 503 `audit.entry-write-unavailable` (NEW) when the entry cannot be written. 501 `audit.object-list-unavailable` (NEW) when the store cannot list the entries of one object.

## Risks

- The person of the Dusty session counted as a different person breaks four-eyes.
- The apply starts before a person confirms.
- A reader of change orders treats a `draft` as a change order. The draft work of `dusty-proposes-change-order` holds the guard on the readers. This change tests the move out of `draft`.
- The confirm passes with a reach on only some units.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | The service refuses an agent confirmer, counts the person of the Dusty session as the author and checks the fresh step when the setting is on. | An agent confirms in a Dusty session, under an approval and with its own token. The person of the Dusty session confirms and then approves under `authorMayApprove` false. Each is refused. |
| port adapter | The adapter writes the confirm and its audit entry in one transaction and keeps the author fixed. | End the Dusty session after the draft and check that the author does not change. |
| HTTP handler | The handler requires a console session when a fresh step is needed, and checks the action for the object. | Confirm with an access token while `freshAuthEnabled` is on and check `mfa.fresh-step-required`. Confirm with a token that lacks `changeorder:confirm` and check 403 `access.denied`. |
| service, reach | The service checks the reach of the person on each unit of the change order. | Remove the reach on one unit of three. The confirm gets 403 `access.denied`, names the unit, and the state stays `draft`. |
| service, state | Only a change order in the state `draft` can be confirmed. | Confirm a change order that is not in the state `draft`. The server refuses it and changes nothing. |
| audit write | The confirm and its entry are in one transaction. | Fail the audit write. The answer is 503 `audit.entry-write-unavailable`, and the state stays `draft`. |
| audit read boundary | The handler checks `objectID` against the ID format. | Send a malformed `objectID` and two `objectID` values. Each is refused. |
| audit read store | `ListObject` of each SQL adapter checks `objectID` again and uses placeholders only. | Call `ListObject` directly with an empty, a malformed and an over-long `objectID`. Each returns `audit.ErrInvalidFilter` and reads nothing. |
