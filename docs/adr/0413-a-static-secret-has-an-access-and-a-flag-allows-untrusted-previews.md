# 413. A static secret has an access, and a flag allows untrusted previews

Status: accepted · 2026-12-05. Records decisions of the project owner of 5 December 2026, relayed by the lead, and decisions of the lead

Changes:

- Extends ADR 203 decision 6: the server exports a static secret only to an open with the access of the secret. A plan never gets a write-only secret.
- Extends ADR 201 decisions 6 and 7: an entry can carry an access. A read entry or a login block can carry the flag "allowed for untrusted previews". A write entry can carry the flag "allowed for review-unit applies".
- Extends ADR 412: closes the credential question of its "Not decided here".
- Extends ADR 412 decision 3: a review unit applies on each push with the flagged write entries of the sandbox profile that `reviewUnits` names. With no such entry, review units are plan-only.
- Changes ADR 407 decision 6: an apply on each push of a review unit in the mode `apply` is the only added automatic start.
- Changes ADR 267 decision 9: an apply on each push of a review unit in the mode `apply` is the only added automatic start.
- Changes ADR 412: "the preview entries of its source unit" now applies only in plan-only mode. In the mode `apply`, plans read the flagged read entries of the sandbox profile.

## Context

ADR 203 decision 6 says: "The plan phase opens with the access `read`, and the apply phase with `write`."

A login block can give a role for each access (ADR 201 decision 2, ADR 200). A static secret has no such role. A plan that opens the profile can read each static secret of it.

Some tools cannot tell a preview from an update. With such a tool, teams split their credentials into separate environments. They then select the environment outside the tool, for example `env open | preview/up`. The credentials then leak into a subshell.

OpenDustpan knows the phase at the open. So the server can select the credential for the phase, and a team needs no selection outside the tool.

RFC 143 asks how an untrusted ref can preview a unit whose profile holds a static key (open question 1, also QRU-2). ADR 412 keeps open the credential that a review unit runs with, until the owner answers QRU-2. On 5 December 2026 the owner answered it.

## Decision

1. **A static secret has an access (owner, 2026-12-05).** A static secret in a profile can carry `access: read` or `access: write`.
   - The server exports it only to an open with that access. The plan phase opens with read, and the apply phase opens with write (ADR 203 decision 6).
   - This extends the role for each access of login blocks (ADR 201, ADR 200) to static values.
   - So one profile for each unit can hold the shared config, a read credential and a write credential.
   - A plan never receives a write-only secret.
2. **The flag "allowed for untrusted previews" (owner, 2026-12-05).**
   - The flag sits on read entries: a static entry or a login block.
   - The profile owner sets it. Setting the flag writes an audit entry.
   - The server judges nothing about the key.
   - A flagged entry previews under the input-path rules of RFC 143.
   - An unflagged entry previews an untrusted ref only after a preview approval.
   - A write entry never reaches a plan.
3. **The proxy (owner, 2026-12-05).** The docs and the console recommend the job proxy. The proxy is never required.
4. **Several profiles (owner, 2026-12-05).** A team can still split its credentials into several profiles through imports (ADR 201). It does not have to.
5. **QRU-2 is closed (owner, 2026-12-05).** A review unit runs with the preview entries of its source unit: the read entries with the flag.
6. **A static secret with no access (lead, 2026-12-05).** A static secret with no access goes to plans and to applies.
   - The flag is the gate for untrusted previews. An unflagged entry already needs a preview approval. So this default does not open the untrusted path.
   - A trusted plan runs only protected code.
   - The API shows the effective access of each entry, for example `read+write (default)`.
   - A profile can hold entries with `access: write` and entries with no access. Then a read of the profile carries a warning, for example "3 entries have no access. Plans receive them."
7. **The credential of a review unit apply (owner, 2026-12-05).**
   - The setting `reviewUnits` names a sandbox profile.
   - A write entry of that profile can carry its own flag, "allowed for review-unit applies".
   - The profile owner sets this flag. Setting the flag writes an audit entry.
   - This flag is separate from the flag "allowed for untrusted previews".
   - The server judges nothing about the key.
   - A review unit applies on each push (ADR 407 decision 6, ADR 412 decision 3). The apply uses the flagged write entries.
   - The plans of a review unit use the flagged read entries (decision 2).
   - The source of these read entries depends on the mode (lead, 2026-12-05):
     - In the mode `apply`, plans read the flagged read entries of the sandbox profile. So the plan matches the apply.
     - In plan-only mode, plans read the flagged read entries of the source unit, as decision 5 says.
     - This refines decision 5. Decision 5 answered for plan-only review units, before a review unit had an apply credential.
   - An apply on each push of a review unit in the mode `apply` is the only automatic start that this decision adds (lead, 2026-12-05). It changes ADR 407 decision 6 and ADR 267 decision 9.
   - The preview approvals and the input-path rules of RFC 143 apply to the plans and to the applies.
   - When `reviewUnits` names no sandbox profile, review units are plan-only.
   - When the profile has no flagged write entry, review units are plan-only.
   - In plan-only mode, the API and the plan comment say so, with the reason. There is no silent fallback.
   - The lead made the calls below (lead, 2026-12-05). They bind later changes. They do not change the owner's words above.
   - **The sandbox profile and who can set it (lead, 2026-12-05).**
     - The sandbox profile is in the same namespace as the unit.
     - Setting `reviewUnits.sandboxProfile` needs `namespace:manage` and `profile:read`.
     - An unknown ID gets 422.
     - An ID that the caller cannot read also gets 422. So the response does not show that the ID exists.
   - **The approval of the head SHA (lead, 2026-12-05).** The apply waits for a valid preview approval of the head SHA. An approval of an older SHA does not start the apply of a new head.
   - **The revision of the sandbox profile (lead, 2026-12-05).**
     - The plan stores the revision of the sandbox profile.
     - At the apply open, the read at that time wins.
     - A changed revision stops the apply with `profile-changed`.
     - A removed entry or a removed flag stops the apply with `apply-entry-removed`.
     - The two rules above overlap with the mode check. When the current revision has no flagged write entry, the mode check stops first. The reason is `mode-changed`, not `apply-entry-removed`.
     - Each stop writes an audit entry. There is no fallback.
   - **The check at the apply open (lead, 2026-12-05).**
     - The plan record stores the pair of the profile ID and the revision number. The profile ID is the stable ID of the sandbox profile.
     - At the apply open, one read checks all of these again:
       - `enabled` is true.
       - The effective mode is `apply`.
       - `sandboxProfile` equals the stored ID.
       - The revision equals the stored revision.
     - On any difference, nothing opens. The apply stops with `review-units-disabled`, `mode-changed`, `sandbox-profile-changed` or `profile-changed`.
     - The stop writes an audit entry and a line in the summary comment. The next push plans again.

## Not decided here

- The names and the syntax of the access and of the flag in the profile document. The OpenSpec change gives them, inside the entry rules of ADR 201.
- The name and the syntax of the flag "allowed for review-unit applies", and the shape of the sandbox profile reference in `reviewUnits`. The OpenSpec change gives them. The reference is a stable ID (ADR 362). Issue 4788 tracks the build of the access and of the two flags.

## Consequences

- One profile for each unit can serve the plan and the apply. The plan never gets the write credential.
- RFC 143 has no open question now.
- ADR 412 has no open credential question now.
- A review unit applies only with write entries that the profile owner flagged for it. Otherwise it is plan-only, and the API and the plan comment give the reason (decision 7).
- The OpenSpec change for previews of untrusted refs and for review units uses this ADR.

## Changelog

- 2026-12-05, amendment (ADR 413), with the owner's word of 2026-12-05:
  adds decision 7, the credential of a review unit apply. The status line
  now says "decisions of the project owner". The "Changes" list gets an
  item for ADR 412 decision 3, and the item for ADR 201 names the new flag.
  Decisions 1 to 6 do not change.
- 2026-12-05, amendment (ADR 413), with the lead's word of 2026-12-05:
  decision 7 gets the source of the plan read entries for each mode. This
  refines decision 5. The "Changes" list gets items for ADR 407 decision 6
  and ADR 267 decision 9: an apply on each push of a review unit in the mode
  `apply` is the only added automatic start.
- 2026-12-05, amendment (ADR 413), with the lead's word of 2026-12-05:
  decision 7 gets four calls of the lead. They are the namespace and the
  permissions of the sandbox profile, the approval of the head SHA, the
  revision of the sandbox profile, and the check at the apply open. The
  "Changes" list gets an item for ADR 412: its words "the preview entries of
  its source unit" apply only in plan-only mode. The owner's words do not
  change.
- 2026-12-05, wording refinement (ADR 365), with the lead's word of
  2026-12-05: the revision call of decision 7 gets a line on its overlap
  with the mode check. When the last flagged write entry is removed, the
  reason is `mode-changed`, not `apply-entry-removed`. The check at the
  apply open already ran the mode check first. The owner's words do not
  change.
- 2026-12-05, wording refinement (ADR 365), with the lead's word of
  2026-12-05: the check at the apply open in decision 7 said "The plan
  record stores the stable ID of the sandbox profile and its revision ID."
  It now says "The plan record stores the pair of the profile ID and the
  revision number. The profile ID is the stable ID of the sandbox
  profile." A revision has no ID of its own. The stored revision is the
  pair of the stable profile ID and the revision number (lead, 2026-12-05),
  as the OpenSpec change for review units already says. The call does not
  change. The owner's words do not change.
