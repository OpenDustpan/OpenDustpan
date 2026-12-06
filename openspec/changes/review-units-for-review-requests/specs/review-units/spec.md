## ADDED Requirements

### Requirement: Setting of review units

The namespace setting `reviewUnits` SHALL turn review units on. When `enabled` is `true`, `timeToLive` and `afterDestroy` SHALL be required and SHALL have no default.

#### Scenario: Turn on without afterDestroy
- **WHEN** a principal with `namespace:manage` sets `enabled` to `true` with no `afterDestroy`
- **THEN** the server refuses with 422 after-destroy required, names the two values, and stores nothing

#### Scenario: Turn on past the maximum
- **WHEN** a principal sets `timeToLive` past the namespace maximum `ephemeralTimeToLive`
- **THEN** the server refuses with 422 time-to-live past maximum and names the maximum

#### Scenario: Turn on without a runner pool
- **WHEN** a principal turns review units on in a namespace with no runner pool for jobs
- **THEN** the server refuses with 409 `runner.pool-required`

### Requirement: Review unit on open

When a review request opens with review units on, the server SHALL start one unit of the origin `review-request` for each matched source unit. The unit uses the code of the source unit at the head SHA.

#### Scenario: Review request opens
- **WHEN** a review request opens on the repository of the code location of a source unit, and review units are on
- **THEN** the server starts one unit of the origin `review-request` at the head SHA, stores the link record, and writes an audit entry

#### Scenario: Setting off
- **WHEN** a review request opens and review units are off
- **THEN** the server starts no unit

### Requirement: No review unit for a fork

If the head repository is not the repository of the source unit, then the server SHALL start no unit. It SHALL write an audit entry with the reason fork-head.

#### Scenario: Fork review request
- **WHEN** a review request comes from a fork
- **THEN** no unit starts and the audit entry has the reason fork-head

#### Scenario: Forge read fails
- **WHEN** the server cannot read the review request from the forge
- **THEN** no unit starts and the audit entry has the reason forge-unavailable

### Requirement: Limit of open review units

When a namespace has 20 open review units, the server SHALL start no more and SHALL record the reason limit.

#### Scenario: Twenty-first review request
- **WHEN** a 21st review request opens in the namespace
- **THEN** no unit starts and the reason is limit

### Requirement: Update on push

When a push reaches a review request with a review unit, the server SHALL record the new head SHA. It SHALL start a plan of the review unit at that SHA, with the source kind forge.

#### Scenario: Push plans the review unit
- **WHEN** a push reaches the review request
- **THEN** the link record holds the new head SHA and a plan of the review unit starts at that SHA

#### Scenario: Push applies in the mode apply
- **WHEN** a push reaches the review request, and `sandboxProfile` names a profile with a write entry with the flag "allowed for review-unit applies"
- **THEN** the plan starts, and its apply follows with that flagged write entry only

### Requirement: Mode of review units

The server SHALL apply a review unit only in the mode `apply`. The mode SHALL be `plan-only` when `sandboxProfile` is empty, when the profile is deleted, or when the profile has no write entry with the flag "allowed for review-unit applies". A plan SHALL never read a deleted profile (lead, 2026-12-06). The apply open SHALL never give `sandbox-profile-deleted` or map it to `mode-changed`. The setting read, the list of review units and the summary comment SHALL show the mode and the reason.

#### Scenario: No sandbox profile
- **WHEN** review units are on and `sandboxProfile` is empty
- **THEN** each push starts a plan and no apply, and the setting read and the summary comment show `plan-only` with the reason `no-sandbox-profile`

#### Scenario: No flagged write entry
- **WHEN** `sandboxProfile` names a profile that has write entries, and none carries the flag "allowed for review-unit applies"
- **THEN** each push starts a plan and no apply, and the setting read and the summary comment show `plan-only` with the reason `no-flagged-write-entry`

#### Scenario: Sandbox profile by stable ID
- **WHEN** a principal sets `sandboxProfile` to a profile name, an unknown ID or an ID of another namespace
- **THEN** the server refuses with 422 sandbox profile not found and stores nothing

#### Scenario: Sandbox profile the caller cannot read
- **WHEN** a principal with `namespace:manage` sets `sandboxProfile` to the ID of a profile on which it has no `profile:read`
- **THEN** the server refuses with the same 422 sandbox profile not found as for an unknown ID, with the same body, and stores nothing

#### Scenario: Deleted sandbox profile at the PUT
- **WHEN** a principal sets `sandboxProfile` to the ID of a deleted profile of the namespace
- **THEN** the server refuses with the same 422 sandbox profile not found and the same body as for an unknown ID. It stores nothing (lead, 2026-12-06)

#### Scenario: Rename keeps the link
- **WHEN** the owner renames the sandbox profile
- **THEN** the setting keeps the same profile ID, and the read shows the new name as a label

### Requirement: Deleted sandbox profile

A sandbox profile SHALL count as deleted when its deletion time is set (`deleted_at_ms` is not 0). Each rule of this spec for a deleted profile SHALL use this definition.

#### Scenario: Deletion time set
- **WHEN** the deletion time of the profile that `sandboxProfile` names is set
- **THEN** each rule of this spec for a deleted profile applies to that profile

### Requirement: Reason of a deleted sandbox profile

The reason `sandbox-profile-deleted` SHALL take precedence over `no-flagged-write-entry`. `sandbox-profile-deleted` SHALL be a reason of the mode at a push, the plan open included, and in the setting read only (lead, 2026-12-06). The list of review units and the summary comment SHALL show it as the mode at the push. It SHALL never stop the apply open, and the apply open SHALL never map it to `mode-changed`.

#### Scenario: Deleted sandbox profile at a push
- **WHEN** review units are on, and `sandboxProfile` holds the ID of a profile whose deletion time is set. That profile has a flagged write entry and a flagged read entry
- **THEN** each push starts a plan and no apply. The plan reads the profile of the source unit and never the deleted profile. No entry of the deleted profile opens. The setting read and the summary comment show `plan-only` with the reason `sandbox-profile-deleted` (lead, 2026-12-06)

#### Scenario: Deleted profile with no flagged write entry
- **WHEN** `sandboxProfile` holds the ID of a deleted profile that has no flagged write entry
- **THEN** the setting read and the summary comment show `plan-only` with the reason `sandbox-profile-deleted`, not `no-flagged-write-entry`

#### Scenario: Profile deleted between the push and the plan open
- **WHEN** the mode at a push is `apply`, and the sandbox profile is deleted before the plan open
- **THEN** the plan open gives `plan-only` with the reason `sandbox-profile-deleted`, no entry opens, and no apply starts (lead, 2026-12-06)

### Requirement: Credentials of a review unit apply

The apply of a review unit SHALL open only the write entries of the sandbox profile that carry the flag "allowed for review-unit applies". The preview approvals and the input-path rules SHALL apply to the apply as to the plan. The read of the sandbox profile at the apply open SHALL win.

#### Scenario: Unflagged entries never reach the apply
- **WHEN** the sandbox profile has a flagged write entry, an unflagged write entry, an entry with no access and a read entry flagged "allowed for untrusted previews"
- **THEN** the apply opens the flagged write entry only

#### Scenario: Apply waits for a preview approval
- **WHEN** the diff of the head SHA touches a path outside the input paths, and no valid preview approval exists for that SHA
- **THEN** the apply does not open the sandbox profile and waits for the approval

#### Scenario: Profile changed between plan and apply
- **WHEN** a new revision of the sandbox profile is written after the plan and before the apply open, and each flagged write entry of the stored revision stays flagged
- **THEN** the apply opens nothing, stops with the reason `profile-changed`, and writes an audit entry

#### Scenario: Approval of an older SHA
- **WHEN** a valid preview approval exists for an older head SHA only, and a push moves the head to a new SHA whose diff needs an approval
- **THEN** the apply of the new head does not start, opens no entry, and waits for an approval of the new head SHA

#### Scenario: Flag claimed outside the profile
- **WHEN** a branch file or a job input claims the flag "allowed for review-unit applies" for an entry
- **THEN** the apply ignores the claim and opens only the entries flagged in the stored profile revision

### Requirement: Removed flagged entry at the apply open

When the current revision lacks a flagged write entry of the stored revision, the apply SHALL open nothing and stop with the reason `apply-entry-removed`, unless the current revision has no flagged write entry. When the current revision has no flagged write entry and the profile is not deleted, the mode check SHALL stop the apply first. Then the revision check SHALL not run, and the reason SHALL be `mode-changed`, not `apply-entry-removed`.

#### Scenario: Flagged entry removed between plan and apply
- **WHEN** the profile owner removes a flagged write entry, or its flag, after the plan, and another flagged write entry stays, so the mode stays `apply`
- **THEN** the apply opens nothing, stops with the reason `apply-entry-removed`, and writes an audit entry

#### Scenario: Last flagged entry removed between plan and apply
- **WHEN** the profile owner removes the last flagged write entry, or its flag, after the plan, so no flagged write entry stays
- **THEN** the apply opens nothing, stops with the reason `mode-changed`, not `apply-entry-removed`, and writes one denial audit entry

#### Scenario: Only flagged entry replaced by an entry with the same name
- **WHEN** after the plan, the profile owner replaces the only flagged write entry with a new flagged write entry of the same name. The new entry has another stable entry ID
- **THEN** the mode stays `apply`, and the apply opens nothing, stops with the reason `apply-entry-removed`, and writes one denial audit entry

### Requirement: Plan record of the sandbox profile

The plan record SHALL store the revision that the plan read as one reference: the pair of the stable ID of the sandbox profile and the revision number. The apply open SHALL compare the whole pair.

#### Scenario: Plan record in the mode apply
- **WHEN** a plan of a review unit runs in the mode `apply`
- **THEN** the plan record stores the mode and the pair of the stable ID of the sandbox profile and the revision number that the plan read

#### Scenario: Same revision number of another profile
- **WHEN** `reviewUnits.sandboxProfile` is switched after the plan to another profile whose current revision has the same number as the stored revision
- **THEN** the pairs differ, and the apply opens nothing and stops with the reason `sandbox-profile-changed`

### Requirement: Check again at the apply open

In one read, the apply open SHALL check these again. `reviewUnits.enabled` SHALL be `true`. The mode check SHALL hold when the profile that `sandboxProfile` names is deleted, or when the effective mode is `apply`. For a deleted profile, the ID check SHALL stop the apply. The revision SHALL equal the stored revision. On any difference, it SHALL open nothing and stop with the reason `review-units-disabled`, `mode-changed`, `sandbox-profile-changed`, `profile-changed` or `apply-entry-removed`.

#### Scenario: Sandbox profile cleared between plan and apply
- **WHEN** `reviewUnits.sandboxProfile` is cleared after the plan and before the apply open
- **THEN** the apply opens nothing, stops with the reason `mode-changed`, writes a denial audit entry and a line in the summary comment, and the next push plans in plan-only mode

#### Scenario: Review units turned off between plan and apply
- **WHEN** `reviewUnits.enabled` is set to `false` after the plan and before the apply open
- **THEN** the apply opens nothing, stops with the reason `review-units-disabled`, and writes a denial audit entry and a line in the summary comment

#### Scenario: Mode changed between plan and apply
- **WHEN** the sandbox profile loses its last flagged write entry after the plan, so the effective mode becomes `plan-only` before the apply open
- **THEN** the apply opens nothing, stops with the reason `mode-changed`, not `apply-entry-removed`, writes a denial audit entry and a line in the summary comment, and the next push plans in plan-only mode

### Requirement: ID check at the apply open

The ID check SHALL hold when `sandboxProfile` equals the stored ID, that profile is not deleted, and the stored pair resolves (lead, 2026-12-06). Otherwise it SHALL stop the apply with the reason `sandbox-profile-changed`.

#### Scenario: Sandbox profile switched between plan and apply
- **WHEN** `reviewUnits.sandboxProfile` is set to another profile with a flagged write entry after the plan and before the apply open
- **THEN** the apply opens nothing, stops with the reason `sandbox-profile-changed`, writes a denial audit entry and a line in the summary comment, and the next push plans again

### Requirement: Order of the checks at the apply open

The checks at the apply open SHALL run in this order: read, enabled, mode, sandbox profile ID, revision (lead, 2026-12-06). The first check that stops the apply SHALL name the one reason, with one denial audit entry. The reasons are `profile-unavailable` (read), `review-units-disabled` (enabled), `mode-changed` (mode), `sandbox-profile-changed` (ID), and `profile-changed` or `apply-entry-removed` (revision). The mode check SHALL hold for a deleted profile, and the ID check SHALL stop the apply.

#### Scenario: Two changes between plan and apply
- **WHEN** after the plan and before the apply open, one new revision of the sandbox profile changes the value of an entry and removes the flag of the last flagged write entry, so the mode and the revision both differ
- **THEN** the apply opens nothing and stops with the reason `mode-changed` only, the reason of the first check in the order, not `profile-changed` or `apply-entry-removed`, and writes one denial audit entry

#### Scenario: Removed entry and changed value in one revision
- **WHEN** between the plan and the apply open, one new revision removes a flagged write entry. It also changes the value of another flagged write entry that stays
- **THEN** the mode stays `apply`, and the apply opens nothing and stops with the reason `apply-entry-removed` only, not `profile-changed`, and writes one denial audit entry

### Requirement: Failed read or deleted sandbox profile at the apply open

The apply open SHALL read the setting and the sandbox profile before any check. When that read fails, it SHALL open nothing and stop with the reason `profile-unavailable` (lead, 2026-12-06). The mode check SHALL hold for a deleted profile. The ID check SHALL stop the apply with `sandbox-profile-changed`, unless an earlier check stops the apply (lead, 2026-12-06). A stored pair that does not resolve SHALL be a value of the read, not a read error.

#### Scenario: Profile read fails at the apply open
- **WHEN** the read of the setting or of the sandbox profile fails at the apply open
- **THEN** the apply opens nothing and falls back to nothing. It stops with the reason `profile-unavailable`, writes one denial audit entry and a line in the summary comment, and the next push plans again

#### Scenario: Sandbox profile deleted between plan and apply
- **WHEN** after the plan and before the apply open, the sandbox profile is deleted, or its stored pair of the profile ID and the revision number no longer resolves. The requirement "Deleted sandbox profile" defines a deleted profile. `reviewUnits.sandboxProfile` still holds its ID
- **THEN** the apply opens nothing, stops with the reason `sandbox-profile-changed`, not `mode-changed`, and writes one denial audit entry and a line in the summary comment

#### Scenario: Deleted profile still named gives sandbox-profile-changed
- **WHEN** after the plan, the profile owner writes a new revision of the sandbox profile with no flagged write entry, and then deletes the profile, and `reviewUnits.sandboxProfile` still holds its ID
- **THEN** the mode check holds for the deleted profile and computes no mode from it (lead, 2026-12-06, confirmed). The ID check stops the apply with the reason `sandbox-profile-changed` only, not `mode-changed`, with one denial audit entry

#### Scenario: Review units turned off and profile deleted
- **WHEN** after the plan, `reviewUnits.enabled` is set to `false`, and the sandbox profile is deleted
- **THEN** the enabled check runs first, and the apply opens nothing and stops with the reason `review-units-disabled` only, with one denial audit entry

### Requirement: Match of entries across revisions

The apply open SHALL match an entry of the stored revision with an entry of the current revision by its stable entry ID only, never by its name or its position.

#### Scenario: Flagged entry renamed between plan and apply
- **WHEN** the profile owner renames a flagged write entry, or moves it to another position, after the plan, and the entry keeps its stable entry ID and its flag
- **THEN** the apply matches it as the same entry by its stable entry ID, opens nothing, and stops with the reason `profile-changed`, not `apply-entry-removed`

#### Scenario: Flagged entry replaced by an entry with the same name
- **WHEN** the profile owner removes a flagged write entry after the plan, and adds a new flagged write entry with the same name and position, and another flagged write entry of the stored revision stays
- **THEN** the new entry has another stable entry ID, so the apply opens nothing and stops with the reason `apply-entry-removed`

### Requirement: One read snapshot for the check and the export

The apply open SHALL run the checks and export the flagged write entries from the same read snapshot. A write after that snapshot SHALL NOT reach the export of this open.

#### Scenario: Write after the check snapshot
- **WHEN** a new revision of the sandbox profile is written after the apply open read its snapshot and before the export
- **THEN** the open exports only the flagged write entries of the snapshot that it checked, and no value of the new revision reaches this apply

#### Scenario: Setting change after the check snapshot
- **WHEN** `reviewUnits.enabled` is set to `false`, or `reviewUnits.sandboxProfile` is switched or cleared, after the apply open read its snapshot and before the export
- **THEN** the open uses only the setting and the profile revision of the snapshot that it checked, and the change applies from the next apply open

#### Scenario: Setting change before the check snapshot
- **WHEN** `reviewUnits.sandboxProfile` is switched after the plan and before the apply open reads its snapshot
- **THEN** the snapshot holds the new setting, and the apply opens nothing and stops with the reason `sandbox-profile-changed`

### Requirement: Credentials of a review unit plan

In the mode `apply`, the plan of a review unit SHALL read the sandbox profile. In plan-only mode, it SHALL read the profile of its source unit. The plan SHALL open only the read entries of that profile that carry the flag "allowed for untrusted previews". It SHALL open no write entry and no entry with no access.

#### Scenario: Plan in the mode apply reads the sandbox profile
- **WHEN** the mode is `apply`, and the sandbox profile and the profile of the source unit each have a flagged read entry
- **THEN** the plan opens the flagged read entry of the sandbox profile only, and the plan record stores the revision of the sandbox profile

#### Scenario: Plan in plan-only mode reads the source unit
- **WHEN** the mode is `plan-only`, and the profile of the source unit has a flagged read entry
- **THEN** the plan opens the flagged read entry of the source unit only

#### Scenario: Write entry never reaches the plan
- **WHEN** the profile that the plan reads has a write entry and a flagged read entry
- **THEN** the plan opens the flagged read entry only

#### Scenario: Entry with no access never reaches the plan
- **WHEN** the profile that the plan reads has a static secret with no access, shown as `read+write (default)`
- **THEN** the plan does not open that entry

#### Scenario: Unflagged entry without a preview approval
- **WHEN** the profile that the plan reads has an unflagged read entry and no preview approval exists for the head SHA
- **THEN** the plan does not open that entry

#### Scenario: Unflagged read entry of the sandbox profile after an approval
- **WHEN** the mode is `apply`, the sandbox profile has an unflagged read entry, and a valid preview approval exists for the head SHA
- **THEN** the plan opens that entry, as for an unflagged read entry of the source unit

#### Scenario: Setting none
- **WHEN** `reviewRequestPlans.profiles` is `none`
- **THEN** the plan opens no entry

### Requirement: End on close

When a review request closes or merges, the server SHALL end its review units through the end call, with the reason. It SHALL write an audit entry for each.

#### Scenario: Close
- **WHEN** a review request closes
- **THEN** each of its review units goes to the destroy path with the reason review-request-closed

#### Scenario: Merge
- **WHEN** a review request merges
- **THEN** each of its review units goes to the destroy path with the reason review-request-merged
