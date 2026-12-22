---
version: 1
---

Issue: #4788.

## Why

**Persona: namespace administrator.** One profile holds the config and the credentials of a stack or a workspace. The administrator wants a plan to get the credential that reads, and an apply to get the credential that writes. They also want to say which credential a plan of an untrusted ref gets, and which one the apply of a review unit gets. Main has no place for either fact: each secret of a profile looks the same.

The user path this change must make work:

1. **API.** Save a profile with `POST /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/revisions`. One secret has `$access: read` and one has `$access: write`.
2. **API.** Read the profile. Each entry shows its ID, its access and its flags. A secret with no access shows `read+write (default)`.
3. **API.** Set `$allowUntrustedPreviews: true` on the read entry with a second save. A person who has only `profile:write` gets 403.
4. **Docs page.** Follow `docs/reference/profiles-api.md` for the keys, the rules and the errors.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A create, a save, a rollback or a tag move sets, clears or carries over a flag, and the caller cannot manage the profile. | 403 with the NEW code `profile.flag-change-needs-manage`. It names each entry. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}` |
| A change puts a stored secret under another entry or another access, and the caller cannot open the profile. | 403 with the code `profile.routing-change-needs-open`. It names the entry and the action `profile:open`. For a `$sealed` text with no `$id`, it says to read the profile again and to keep the `$id` line. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}` |
| A flag does not fit the access of the entry, or `$access` is on a plain value. | 400 with the code `profile.invalid`. It names the path and the rule. | `POST /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/revisions` |
| The document names an entry ID that the revision before does not hold, or names one ID two times. | 400 with the code `profile.invalid`. It says to remove `$id` for a new entry. | `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}` |

## What Changes

- NEW entry key `$access` with the values `read` and `write`. Only an entry with `$secret` or `$sealed` can hold it.
- NEW entry keys `$allowUntrustedPreviews` and `$allowReviewUnitApplies`, each with the value `true`. The first one needs `$access: read`. The second one needs `$access: write`.
- NEW field `allowUntrustedPreviews` on a login block of `providers`.
- NEW entry key `$id` and NEW block field `id`. The server writes them at a save. The ID stays the same after a rename and after a move, because the person keeps the key in the text.
- A change that sets, clears or carries over a flag needs `profile:manage` as well as `profile:write`. This rule applies to a create, a save, a rollback and a tag move. A retract needs `profile:manage` already. A refusal writes an audit entry with the outcome denied.
- A stored secret is bound to the ID and the access of its entry. A change that puts it under another ID or another access needs `profile:open`.
- An import brings no flag. A value of an expression keeps the access of the secrets that it reads.
- The profile API shows the ID, the access and the flags of each entry and of each login block. A profile that holds an entry with `$access: write` and an entry with no access shows a warning with the count.
- Docs: the keys, the rules and the errors in `docs/reference/profiles-api.md`.

Out of scope:

- An open with the access `read` or `write`. Main has only opens of a person, and their access is `open` (ADR 205 decision 4). The change that adds the open of a job uses the access of this change. Proof: `profile.OpenInput` has no access, and `Service.Open` refuses a job token.
- The open of a person. It gives every entry, as on main. The new facts limit no person yet.
- The preview approval, the setting `reviewRequestPlans.profiles`, and the setting `reviewUnits`. They read the flags of this change.
- The console page.
- The attachment of a profile to a unit. Main has none. An attached profile keeps its own flags, and the change that adds attachments tests that.

## Usability

Where the path still costs the person time or surprises them:

- A person who keeps the document in Git must take the text back after the first save, or each save makes new entry IDs. The docs page says so.
- A save of an old copy of the text can clear a flag. The save then needs `profile:manage`, and the error names the entry.
- Some actions of a person with only `profile:write` stop to work. No built-in role is in this position, only a custom role. The actions are: a rollback or a tag move to a revision with another value of a secret, a new tag on a revision with a secret, and a save that sends a `$sealed` text back without its `$id`. Each needs `profile:open`. Main allows them today. The first change of a profile from before this change needs `profile:open` too, because its entries have no IDs. Without this rule, a person can move an old write secret into an entry for plans in two steps.

## What main already does

- `RoutingChanges` compares two documents, and a routing change needs `profile:open`. (`pkg/profile/document.go`, `pkg/profile/service.go`)
- `checkMoveRouting` applies the same rule to a tag move and to a retract. A rollback and a tag move write a denied audit entry. A create and a save do not: that entry is new work of this change. (`pkg/profile/service_tags.go`, `pkg/profile/service_retract.go`)
- `Document.Seal` rewrites the nodes of the document at a save, so the server already writes a key into an entry. (`pkg/profile/document.go`)
- `Entry.setMeta` refuses an unknown entry key. (`pkg/profile/document_check.go`)
- `profile:manage` allows the delete of a profile. (`pkg/identity/identity.go`)

## ADR check

**ADR 413: A static secret has an access, and a flag allows untrusted previews** (owner-tagged: decisions 1, 2 and 7).

- Decisions that apply: 1 (current), 2 (extended by ADR 418), 6 (current), 7 (current).
- Changed by: ADR 418 extends decision 2. Current rule: this ADR, with ADR 418.
- Quote: "A static secret in a profile can carry `access: read` or `access: write`."
- Quote: "The profile owner sets it. Setting the flag writes an audit entry."
- Quote: "The server exports it only to an open with that access."
- Quote: "This flag is separate from the flag \"allowed for untrusted previews\"."
- Quote: "The names and the syntax of the access and of the flag in the profile document. The OpenSpec change gives them, inside the entry rules of ADR 201."
- Effect: this change gives the names, the syntax and the guard.
- Conflict: none in this change. It exports nothing and changes no open. The words of decision 1 and the open of a person on main differ. The lead put that question to the owner, see "What does an open of a person get?" below.

**ADR 201: The profile document, imports and expressions** (not owner-tagged).

- Decisions that apply: 6 and 7 (extended by ADR 413).
- Changed by: ADR 222, 224, 226, 228, 241, 286 and 413. Current rule: this ADR, with those.
- Quote: "A map whose keys start with `$` is an **entry**."
- Effect: the new facts of a value are entry keys. A block has no `$` keys, so its fields have plain names.
- Conflict: none.

**ADR 202: Secrets, revisions, tags, change approvals and rotation of profiles** (not owner-tagged).

- Decisions that apply: 1 and 2 (decision 2 changed by ADR 341).
- Changed by: ADR 222, 224, 225, 341 and 432. Current rule: this ADR, with those.
- Quote: "A rollback, a tag move and the apply of a draft compare the document before and after with the same rule."
- Effect: the flag rule compares the same two documents at the same points.
- Conflict: none.

**ADR 203: Opening a profile: sessions, attachments, delivery, actions and audit** (not owner-tagged).

- Decisions that apply: 6 (extended by ADR 413) and 11 (current).
- Changed by: ADR 210, 222, 225, 241, 286, 300, 353, 392 and 413. Current rule: this ADR, with those.
- Quote: "Change the rules and the settings, rename, delete, restore, retract, deletion protection."
- Effect: `profile:manage` holds the rules of a profile, so this change uses it for the flags.
- Conflict: none.

**ADR 205: The claims of an issued token and the subject** (not owner-tagged).

- Decisions that apply: 4 (changed by ADR 263).
- Changed by: ADR 263, 286 and 354. Current rule: this ADR, with those.
- Quote: "`open`: every other open, for example a person in the console"
- Effect: the access of an open of a person is `open`. This change does not change what that open gets.
- Conflict: none.

**ADR 362: Owner decisions of 8 November 2026: stable IDs** (owner-tagged: decision 1).

- Decisions that apply: 1 (extended by ADR 424).
- Changed by: ADR 363 and ADR 424. Current rule: this ADR, with those.
- Effect: a consumer names an entry by its ID and never by its path.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- **Who is "the profile owner"?** ADR 413 uses the words, and main has no such role or grant. Answer (lead, 2026-12-21): a principal with `profile:manage` on the profile. This holds also for a rollback, a retract and a tag move that brings a flag back. Of the built-in roles, `admin`, `account-administrator` and `site-administrator` hold `profile:manage`. Each of them also holds `profile:write` and `profile:open`, so the new refusals reach only a principal with a custom role. The docs page names the roles.
- **What does an open of a person get?** This change leaves the open of a person as main has it (lead, 2026-12-22). The literal words of ADR 413 decision 1 differ, so the lead asked the project owner for the final rule. The change that adds the open of a job carries that rule.
- **Can a login block carry the flag for the applies of review units?** No, only a static secret with `$access: write` (lead, 2026-12-22). ADR 413 decision 7 names a write entry, and decision 2 names a login block. The save refuses the flag on a block, and the error says why. A later change can add it without a break.
- **Does a flag count through an import or an attachment?** Through an import, no. An attached profile keeps its own flags (lead, 2026-12-22).
- **Can a person with only `profile:write` lose the three actions under "Usability"?** Yes (lead, 2026-12-22). A rollback can undo the change of a secret from read and write to write only, and the access must protect that case. A rollback or a tag move between revisions with the same secrets, IDs and accesses still needs only `profile:write`.
