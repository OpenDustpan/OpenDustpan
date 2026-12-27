## Context

A profile revision holds one YAML text. The server parses it, seals each `$secret` and stores the text. A revision never changes. The flags decide which credential an untrusted plan or an automatic apply gets, so this is security code.

## Decisions

1. **The facts are in the document.** Each fact is a key of the entry in the text of the revision. So a revision, a tag and a comparison of revisions cover the flags with no second store. A plan that stored a revision number finds each later change of a flag as a change of the revision.
2. **The server writes the ID.** The save gives an ID to each entry and to each login block that has none. An ID in the text of a save must be one of the revision that the save replaces, and each ID occurs one time. A rollback stores the document of an earlier revision of the same profile, so it brings back the IDs of that revision. A create accepts no ID. A person who renames or moves an entry keeps the key, so the ID stays. A person who removes an entry and adds one with the same name has no key, so the entry gets a new ID. The server never compares paths to guess a rename. A plain value that is not an entry map has no ID, because it carries no fact that a consumer matches.
3. **A stored secret is bound to its entry.** The identity of a stored secret is the ID of its entry, the bytes after the base64 decode, and its access. A document can hold a stored secret with no more right than `profile:write` only when the document before holds the same three facts together. Each other stored secret needs `profile:open`: under another ID, with another access, in a new entry, from an older revision, or in a document with no document before. So it does not matter how the text got there, in one save or in two. A revision from before this change has no IDs, so each of its secrets counts as a new entry one time: the first save, and a rollback or a tag move that has such a revision on one side or on both, needs `profile:open`. No tag shipped such a revision, so no code matches it by path. The parser refuses base64 that is not the canonical form, so one secret has one text. A `$secret` in plain text is not a stored secret: the person knows the value. The save records which entries arrive as `$secret` before it seals them. A comparison of two stored revisions (a rollback or a tag move) has no such record, so there each secret is a stored secret.
4. **A flag needs `profile:manage`.** These are flag changes:
   - A flag that is set or cleared, and the removal of an entry or a block with a flag.
   - A stored secret in an entry with a flag, when rule 3 does not find it in the document before.
   - A login block with a flag whose text changed, or a changed value that the block reads.
   - With no document before, for example a create or a new tag, each flag.
5. **A flag belongs to one document.** An import never brings a flag. An entry that comes from an import has its access and no flag in the profile that imports it. A login block with a flag reads only leaves of its own document. The save follows each input through every expression that it reads, directly or not. It refuses the flag when one of them reads a value that the document does not hold, a map while the profile has imports, the output of another block (`providers.<name>`), or a secret with the access `write`. It also refuses an expression that reads a later expression, because the open computes them in document order and such a read gets the value of an import. It also refuses the flag on a block with the field `login`. The parser checks the form of a flag. `authorizeChange` checks what a block with a flag reads, because only the service has the syntax tree of an expression, and each write calls it. So a change of an imported profile cannot change what a flag allows, and no check must follow the referrers.
6. **The access follows the value.** A value of an expression goes only to an access that each value it reads allows, directly or through other expressions. A read of a path under the value of another expression counts as a read of that value: with `m: ${ values.g }`, the path `values.m.k` reads each secret that `m` reads. The read of a revision and the open use one function for the access, so they cannot differ. A value that reads a read secret and a write secret goes to no plan and to no apply, and the open names it. A value of an expression has no flag.
7. **The comparison ignores the IDs.** `$id` and the `id` of a block are no part of the text that `RoutingChanges` and `FlagChanges` compare. An entry whose ID the server had to make is a new entry for rule 3. A login block is matched by its ID. A block whose ID belonged to a block with another name and another text is a routing change, and a flag change when one of the two has a flag.
8. **The default is visible.** The API gives the effective access as `read`, `write` or `read+write (default)`. The stored text does not change.

The structure that prevents a missed check: the create, the save, the rollback, the tag move and the retract call one unexported function. A retract needs `profile:manage` already, so only its flag refusal cannot occur. It takes both documents and the record of the plain secrets, and it returns the actions that the change needs. No caller compares documents itself.

## Contract

- `profile.RoutingChanges(before, after *Document, reads func(source string) ([][]string, error)) []string`: the function of main for two stored documents, with the binding of rule 3 and the block IDs of rule 7. The service calls `diffRouting`, which also takes how the entries arrived (as `$secret`, or with no `$id`) and returns the missing IDs.
- `flagChanges(before, after *Document, arrived arrival) []string`, not exported. The result is the path of each entry and the name of each block with a flag change, sorted. An empty result means no change. A nil `before` is an empty document.
- `profile.ErrFlagChange`: the error names each change and also wraps `identity.ErrDenied`. The type `profile.FlagError` holds the changes, so that the answer shows the text of the refusal and no text of a fault.
- `profile.RoutingError` gets `MissingIDs []string`: the paths of the refused `$sealed` entries that came with no `$id`. The answer then says to read the profile again and to keep the `$id` line. `RoutingChanges` returns this list too.
- When a change breaks both rules, the answer is `profile.flag-change-needs-manage`, and the audit entry names both actions.
- `profile.Entry` gets `ID string`, `Access string`, `AllowUntrustedPreviews bool` and `AllowReviewUnitApplies bool`. `Access` is `""`, `"read"`, `"write"`, `"none"` or `"unknown"`. A document can hold only `read` and `write`. `none` is the access of an expression that reads both. `unknown` is the access of an expression that reads a value of an import, or a map with a later expression: a read of a revision resolves no import and computes nothing.
- An ID is `ent-` and 26 characters of the lower-case base32 alphabet. The server makes it from 128 random bits.
- Response of `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}`, action `profile:read`: each item of `entries` gets `id`, `access`, `allowUntrustedPreviews` and `allowReviewUnitApplies`. NEW `loginBlocks` is a list of `name`, `id` and `allowUntrustedPreviews`. NEW `warnings` is a list of `kind` and `message`.
- Errors: 403 `profile.flag-change-needs-manage` (`ErrFlagChange`), 403 `profile.routing-change-needs-open` (`RoutingError`), 400 `profile.invalid` (`ErrInvalid`).
- Stored schema: no change. The facts are in the column `document` of `profile_revisions`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The parser refuses an unknown access, a flag with another value than `true`, a flag that does not fit the access, and a bad ID. | Parse each bad document and show `ErrInvalid`. |
| fail closed | The save refuses an ID that the document before does not hold, and an ID that occurs two times. | Save the ID of a flagged entry of another profile, and the same ID on two entries. |
| authorize at point of use | The service needs `profile:manage` for a flag change, at a create, a save, a rollback and a tag move. | A caller with `profile:write` and `profile:open` sets a flag, copies a `$sealed` text into a flagged entry, and moves a tag to a revision with a flag. Each gets a denial and a denied audit entry. |
| authorize at point of use | The service needs `profile:open` for a stored secret that is not bound to its entry. | A caller with only `profile:write` removes a write entry in one save and adds its `$sealed` text to a read entry in the next one, changes the padding bits of the base64, swaps the IDs of two entries, and deletes and creates a tag. Each gets a denial. |
| encode or contain | An import brings no flag, and a value of an expression keeps the access of its reads. | Import a profile with a flagged entry and show no flag. Read a write secret in an expression and show that the value has the access `write`. |
| limit the effect | A stored document that fails the parser gives no entry and no flag. | Change a stored row to a write entry with the preview flag and show that the read fails. |

## Risks

- A retract already needs `profile:manage` on main, so the flag rule has no guard there.
- A client that sends a text without the IDs makes new entries. Flags on new entries then need `profile:manage`, and a consumer that stored an old ID stops. Both fail closed.
- A flagged entry keeps its flag when its secret changes to a new plain value. ADR 418 decision 8 makes that change void a preview approval.
