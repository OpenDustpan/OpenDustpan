## Context

A profile revision holds one YAML text. The server parses it, seals each `$secret` and stores the text. A revision never changes. The flags decide which credential an untrusted plan or an automatic apply gets, so this is security code.

## Decisions

1. **The facts are in the document.** Each fact is a key of the entry in the text of the revision. So a revision, a tag and a comparison of revisions cover the flags with no second store. A plan that stored a revision number finds each later change of a flag as a change of the revision.
2. **The server writes the ID.** The save gives an ID to each entry and to each login block that has none. An ID in the text of a save must be one of the revision that the save replaces, and each ID occurs one time. A rollback stores the document of an earlier revision of the same profile, so it brings back the IDs of that revision. A create accepts no ID. A person who renames or moves an entry keeps the key, so the ID stays. A person who removes an entry and adds one with the same name has no key, so the entry gets a new ID. The server never compares paths to guess a rename. A plain value that is not an entry map has no ID, because it carries no fact that a consumer matches.
3. **One function finds the flag changes.** `FlagChanges(before, after)` stands next to `RoutingChanges` and has the same callers. It matches entries by ID. These are flag changes:
   - A flag that is set or cleared, and the removal of an entry with a flag.
   - An entry with a flag whose `$sealed` text is not the text of the same entry in the document before. Without this rule, a person with `profile:write` could copy the `$sealed` text of a production secret into a flagged entry, and an untrusted plan would read it. A new `$secret` in plain text is no flag change: the person knows that value already.
   - A login block with a flag whose text changed, or a changed path that the block reads.
4. **The access of a secret is routing.** A change of `$access` on an entry changes who receives the secret, so it is a routing change. A `$sealed` text that moves to an entry with another access is one too. The key `$id` is no part of the comparison.
5. **The default is visible.** The API gives the effective access as `read`, `write` or `read+write (default)`. The stored text does not change.

The structure that prevents a missed check: the create, the save, the rollback, the tag move and the retract call one unexported function that takes both documents and returns the actions that the change needs. No caller compares documents itself.

## Contract

- `profile.FlagChanges(before, after *Document) []string`: the path of each entry and the name of each block with a flag change, sorted. An empty result means no change. A nil `before` is an empty document.
- `profile.FlagError{Changes []string}`: wraps `identity.ErrDenied`.
- `profile.Entry` gets `ID EntryID`, `Access Access`, `AllowUntrustedPreviews bool` and `AllowReviewUnitApplies bool`. `Access` is `""`, `"read"` or `"write"`.
- `EntryID` is `ent-` and 26 characters of the lower-case base32 alphabet. The server makes it from 128 random bits.
- Response of `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}`, action `profile:read`: each item of `entries` gets `id`, `access`, `allowUntrustedPreviews` and `allowReviewUnitApplies`. NEW `loginBlocks` is a list of `name`, `id` and `allowUntrustedPreviews`. NEW `warnings` is a list of `code` and `message`.
- Errors: 403 `profile.flag-change-needs-manage` (`FlagError`), 403 `profile.routing-change-needs-open` (`RoutingError`), 422 `profile.invalid` (`ErrInvalid`).
- Stored schema: no change. The facts are in the column `document` of `profile_revisions`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The parser refuses an unknown access, a flag with another value than `true`, a flag that does not fit the access, and a bad ID. | Parse each bad document and show `ErrInvalid`. |
| fail closed | The save refuses an ID that the document before does not hold, and an ID that occurs two times. | Save the ID of a flagged entry of another profile, and the same ID on two entries. |
| authorize at point of use | The service needs `profile:manage` for a flag change, at a create, a save, a rollback, a tag move and a retract. | A caller with `profile:write` and `profile:open` sets a flag, copies a `$sealed` text into a flagged entry, and moves a tag to a revision with a flag. Each gets a denial and a denied audit entry. |
| limit the effect | A stored document that fails the parser gives no entry and no flag. | Change a stored row to a write entry with the preview flag and show that the read fails. |

## Risks

- A client that sends a text without the IDs makes new entries. Flags on new entries then need `profile:manage`, and a consumer that stored an old ID stops. Both fail closed.
- A flagged entry keeps its flag when its secret changes to a new plain value. ADR 418 decision 8 makes that change void a preview approval.
