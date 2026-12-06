## Context

A review unit is an ephemeral unit that a review request starts and ends (owner, 2026-12-05; ADR 412). The change `ephemeral-units` builds the model with the two origins `blueprint` and `review-request`. It gives the service calls `StartForReviewRequest` and `End`, the expiry, the destroy path and `afterDestroy`. This change is the trigger: it reads the forge events and calls those service calls.

Main already has the review request record (`pkg/reviewrequest`), the forge port with the review states (`pkg/forge`, `forge.ReviewClosed`) and the run triggers (`pkg/trigger`). The changes `start-plan-on-push-review` and `report-plans-on-review-request` give the plan of each push, one status and one summary comment.

All points of the earlier design have an answer (owner, 2026-12-05):

- A. Apply with no person: a review unit applies on each push with the flagged write entries of the sandbox profile that `reviewUnits` names. ADR 413 decision 7 gives this, with ADR 407 decision 6 and ADR 412 decision 3. With no such entry, the review unit is plan-only (decision 7).
- B. Credentials: ADR 413, with decision 7 for the apply credential (design decisions 6 and 7 below). In the mode `apply`, plans read the sandbox profile; in plan-only mode, the source unit (lead, 2026-12-05).
- C. Source of the definition: the code of the source unit at the head SHA (ADR 412). A blueprint is the origin that a developer starts.
- D. Time to live and `afterDestroy`: the time to live is a safety net, and `afterDestroy` is required (ADR 412, ADR 407 decision 3).

## Decisions

1. **A link record for each review unit.** `pkg/reviewunit` stores the stable IDs of the review request, the source unit and the ephemeral unit. It also stores the head SHA and the reason of a refusal. The name is a label only. The default name is `<source name>-rr<number>`. A name that is taken gets the suffix `-2` up to `-9`. Then the server starts no unit and records the reason `name-taken`.
2. **A namespace setting turns review units on.** The setting `reviewUnits` has the fields `enabled` (default `false`), `timeToLive`, `afterDestroy` and `sandboxProfile`. When `enabled` is `true`, `timeToLive` and `afterDestroy` are required and have no default. `timeToLive` is from 1 hour to the namespace maximum `ephemeralTimeToLive`. A change needs `namespace:manage` and writes an audit entry with the old and the new value. The API shows the effective values. Turning it on with no runner pool for jobs gives 409 `runner.pool-required`. `sandboxProfile` is optional. It holds the stable ID of a profile in the same namespace, never a name (ADR 362) (lead, 2026-12-05). The PUT refuses an ID that the server cannot find with 422 sandbox profile not found. The caller must have `namespace:manage` and also `profile:read` on that profile (lead, 2026-12-05). An ID that the caller cannot read gets the same 422 as an unknown ID. The ID of a deleted profile also gets the same 422 (lead, 2026-12-06). So the answer does not show that the ID exists (lead, 2026-12-05). The read gives the profile ID, its current name as a label, `effectiveMode` (`apply` or `plan-only`) and `planOnlyReason`.
3. **No review unit for a fork.** The head repository of a review request can have another forge ID than the repository of the source unit. Then the review request gets no review unit, at any event. The service reads the review request again through the forge port before each start. A read that fails starts nothing. The server records the reason `fork-head` or `forge-unavailable` and writes an audit entry.
4. **Limits.** A namespace has at most 20 open review units. The 21st review request gets no review unit and the reason `limit`. The API shows the limit and the count.
5. **Lifecycle.** On open, the service calls `StartForReviewRequest` with the review request ID, the source unit, the head SHA and the values of the setting `reviewUnits`. The definition comes from the code of the source unit at the head SHA. On each push, the service records the new head SHA. It starts a plan of the review unit at that SHA through the job service, with the source kind `forge`. In the mode `apply`, the apply of that plan follows (decision 7). Each gate and each approval rule of the review unit applies to it. On close or merge, the service calls `End` with the reason `review-request-closed` or `review-request-merged`. The destroy, its approval wait, its retries and the failed state are those of `ephemeral-units`.
6. **Credentials of a plan (owner, ADR 413; lead, 2026-12-05).** The profile that the plan reads depends on the mode (lead, 2026-12-05). In the mode `apply`, the plan reads the sandbox profile, so the plan matches the apply. In plan-only mode, the plan reads the profile of the source unit (ADR 413 decision 5). This refines decision 5, which answered for plan-only review units. The plan asks with the access `read`. The setting `reviewRequestPlans.profiles` applies first: under `none`, the plan opens no entry (ADR 409 decision 1). Otherwise, the plan opens only the read entries of that profile that carry the flag "allowed for untrusted previews". An unflagged read entry opens only after a valid preview approval of the head SHA. This rule is the same in both modes: in the mode `apply`, it applies to the unflagged read entries of the sandbox profile (lead, 2026-12-05). A write entry never reaches the plan. An entry with no access has the effective access `read+write (default)` (ADR 413 decision 6). It is not a read entry, so it cannot carry the flag and never reaches the plan of a review unit. The proxy is recommended, never required.
7. **The apply credential and the mode (owner, ADR 413 decision 7).**
   - ADR 413 decision 7 says: "A review unit applies on each push (ADR 407 decision 6, ADR 412 decision 3). The apply uses the flagged write entries." For the apply open, it says: "At the apply open, one read checks all of these again" and "On any difference, nothing opens." This decision refines those lead calls with the order of the checks, the match of entries and the read snapshot (lead, 2026-12-05).
   - The apply of a review unit opens the sandbox profile with the access `write`. It opens only the write entries with the flag "allowed for review-unit applies" (lead, 2026-12-05).
   - It opens no unflagged write entry, no read entry and no entry with no access. It opens no entry of the profile of the source unit.
   - The flag "allowed for untrusted previews" does not allow an apply. The flag "allowed for review-unit applies" does not allow a plan.
   - The server judges nothing about the key.
   - The preview approvals and the input-path rules of RFC 143 apply to the plan and to the apply. When the diff needs a preview approval, the apply waits for a valid approval of the head SHA. An approval binds to one SHA. An approval of an older SHA does not start the apply of a new head (lead, 2026-12-05).
   - The mode is `plan-only` when `sandboxProfile` is empty (reason `no-sandbox-profile`). It is also `plan-only` when the profile has no flagged write entry (reason `no-flagged-write-entry`), and when the profile is deleted (reason `sandbox-profile-deleted`, lead, 2026-12-06). A plan never reads a deleted profile. The reason `sandbox-profile-deleted` takes precedence over `no-flagged-write-entry`. `sandbox-profile-deleted` is a reason of the mode at a push, the plan open included, and in the setting read only (lead, 2026-12-06). It never stops the apply open, and the apply open never maps it to `mode-changed`.
   - The service computes the mode at each push, before the plan. The plan record stores the mode, the reason and the revision that it read (lead, 2026-12-05).
   - The stored reference to the revision is the pair of the stable ID of the sandbox profile and the revision number (lead, 2026-12-05). The apply open compares the whole pair. So a revision of another profile with the same number never matches.
   - The setting read, the list of review units and the summary comment show the mode and the reason. There is no silent fallback to another credential.
   - Only stored flags count. The 403 for a flag write by a principal who is not the profile owner lives in the change that builds the flag (issue #4788) (lead, 2026-12-05).
   - **The read that wins (lead, 2026-12-05).** The read at the open of the apply wins, because the server checks authorization at the point of use. The apply compares against the sandbox profile revision that the plan record stores (lead, 2026-12-05). In one read, the open checks all of these again (lead, 2026-12-05):
     - The read of the setting and of the sandbox profile succeeds. Otherwise the reason is `profile-unavailable`, as `forge-unavailable` is for a failed forge read (lead, 2026-12-06).
     - `reviewUnits.enabled` is `true`. Otherwise the reason is `review-units-disabled`.
     - The mode check holds when the profile that `sandboxProfile` names is deleted, or when the effective mode is `apply` (lead, 2026-12-06). Otherwise the reason is `mode-changed`. For a deleted profile, the ID check stops the apply.
     - The ID check: `reviewUnits.sandboxProfile` equals the stored ID, that profile is not deleted, and the stored pair resolves (lead, 2026-12-06). Otherwise the reason is `sandbox-profile-changed`. The spec requirement "Deleted sandbox profile" defines a deleted profile. A deleted profile, or a stored pair that no longer resolves to a revision, gives `sandbox-profile-changed` (lead, 2026-12-06). A stored pair that does not resolve is a value of the read, not a read error, so it never gives `profile-unavailable`.
     - The current revision of that profile equals the stored revision number. Otherwise the reason is `profile-changed`, or `apply-entry-removed` as the next item says.
   - On any difference, the open exports nothing, and the apply stops with the named reason. The checks run in the order above: read, enabled, mode, sandbox profile ID, revision. A failed read runs no check. The mode check holds for a deleted profile and computes no mode from it, so the ID check stops the apply (lead, 2026-12-06, confirmed). For example, after the plan, the profile gets a new revision with no flagged write entry, and then the profile is deleted. The reason is `sandbox-profile-changed` only. A mode check that reads the deleted profile would give `mode-changed`, and the test of this case fails then. An earlier check still wins: when `enabled` is also `false`, the reason is `review-units-disabled` (lead, 2026-12-06). The first difference names the reason, and the apply stops with that one reason only and one denial audit entry. For example, when the mode and the revision both differ, the reason is `mode-changed` only (lead, 2026-12-05).
   - The new revision can lack a flagged write entry of the stored revision. Then the reason is `apply-entry-removed`, not `profile-changed`. This holds unless the current revision has no flagged write entry (lead, 2026-12-05). This rule and the mode check overlap: the removal of the last flagged write entry also changes the mode. The choice is `mode-changed`, because the mode check runs first (lead, 2026-12-05). ADR 413 records this overlap in its changelog. A new flagged write entry with the name of the removed one keeps the mode `apply`, so the reason is `apply-entry-removed`. When one revision removes a flagged write entry and changes the value of another flagged write entry that stays, the reason is `apply-entry-removed` only, with one audit entry. Each stop writes one audit entry and a line in the summary comment.
   - **A failed read at the apply open (lead, 2026-12-06).** This call replaces the call of 2026-12-05, which gave no reason. The read of the setting or of the sandbox profile can fail. Then the open exports nothing and falls back to nothing. The apply stops with the reason `profile-unavailable`, one denial audit entry and a line in the summary comment. The next push plans again.
   - **A deleted sandbox profile (lead, 2026-12-06).** The profile owner can delete the sandbox profile between the plan and the apply. The setting `reviewUnits.sandboxProfile` still holds its ID. Then the open exports nothing, and the apply stops with the reason `sandbox-profile-changed`, one denial audit entry and a line in the summary comment, unless an earlier check stops the apply. This refines the ID check of ADR 413 decision 7.
   - **A deleted sandbox profile at a push (lead, 2026-12-06).** When `sandboxProfile` names a deleted profile at a push, the mode is `plan-only` with the reason `sandbox-profile-deleted`. The setting read and the summary comment show it. A plan never reads a deleted profile; the plan reads the profile of the source unit. No entry of the deleted profile opens. When the profile is deleted between the push and the plan open, the plan open gives `plan-only` with `sandbox-profile-deleted`. Then no entry opens, and no apply starts.
   - **The match of entries across revisions (lead, 2026-12-05).** The open matches an entry of the stored revision with an entry of the current revision by its stable entry ID only, never by its name or its position (ADR 362). A renamed or moved entry is the same entry. A new entry with the name of a removed entry is another entry. The change that builds the flag gives each entry its stable entry ID (Out of scope in the proposal).
   - **One snapshot for the check and the export (lead, 2026-12-05).** The open reads the setting and the sandbox profile in one read snapshot. It runs the checks and exports the flagged write entries from that same snapshot. So no write can come between the check and the use. A write after the snapshot reaches the next open only. This holds for a write of the setting `reviewUnits` too: a change of `enabled` or `sandboxProfile` after the snapshot applies from the next open. A change before the snapshot stops the apply with its reason. The store gives this read as one read transaction, and its conformance suite tests it. The next push plans again. A change after the open does not reach the running apply. Its open session already holds the exported values, as for any open (ADR 203).

## Structure

- NEW package `pkg/reviewunit`: the link record, the errors, the port `reviewunit.Store` and its conformance suite `reviewunittest`. Each write checks the namespace fence and appends its audit entry in the same transaction.
- The read for the apply open is a method of `reviewunit.Store`. No port on main gives it: `profile.Store` and `setting.Store` each read in their own transaction. The method reads the setting `reviewUnits`, the live state of the sandbox profile (its deletion time included) and the stored revision in one read transaction. On main, `jobstore.Tx` reads the `settings` and principal tables in its own transaction in the same way, and its store tests cover that read. The conformance suite gets rows for this method: a consistent snapshot, a write that commits after the read starts and is not visible, a deleted profile, a stored pair that does not resolve, returned as a value and not as an error, and a failed read that returns an error and no partial values.
- NEW package `internal/reviewunitsvc`: the service that reads the forge events and calls `StartForReviewRequest` and `End`.
- The pure function `reviewunit.SameRepository(headRepoID, unitRepoID string) bool` decides the fork rule. It has its own table test.
- Like `pkg/trigger/dispatcher.go`, the service starts each plan through the job service only.

## Risks

- The code of a branch that is not protected runs in the plan and in the apply of the review unit. Decision 6 keeps write entries and unflagged entries away from the plan. Decision 7 gives the apply only the write entries that the profile owner flagged for it.
- A sandbox key in a flagged write entry can change what it reaches. The server judges nothing about the key. The profile owner chooses it, and the docs page says so.
- A review request from a fork on a public repository must never start a review unit.
- A forgotten review unit costs money. The end on close and the time to live of `ephemeral-units` cover it.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | The service accepts only a forge event with a known review request ID, a known repository ID and a known state. | Send an event with an unknown state and an empty repository ID and show that no unit starts. |
| encode or contain | The name of the review unit is built from the source name and the number only, and checked with the unit name rules. | Send a review request number that is not a positive integer and show the refusal. |
| limit | At most 20 open review units in a namespace. | Open 21 review requests and show that the 21st gets the reason `limit`. |
| authorize at point of use | The service checks the namespace setting and the head repository again before each start. | Turn the setting off between the event and the start and show that no unit starts. |
| fail closed | A forge read that fails, and a head repository that differs, start no unit, with an audit entry. | Make the forge read fail and show no unit and an audit entry. |
| boundary check | The PUT of `reviewUnits` accepts `sandboxProfile` only as a profile ID of the namespace that the server finds and the caller can read. | Send a name, an unknown ID, an ID of another namespace and an ID the caller cannot read; show the same 422 for each, with the same body, and no stored change (lead, 2026-12-05). Send the ID of a deleted profile; show the same 422 and the same body (lead, 2026-12-06). |
| authorize at point of use | The apply open reads the flag and the revision of the sandbox profile again. | Remove the flag between the plan and the apply; show that the apply opens nothing. Rename a flagged write entry, and replace one with a new entry of the same name; show that the open matches by the stable entry ID only (lead, 2026-12-05). |
| authorize at point of use | In one read, the apply open checks `enabled`, the mode check, the stored profile ID and the stored revision number (lead, 2026-12-05). | Between the plan and the apply, turn the setting off, clear `sandboxProfile`, switch it to another profile and change the mode; each time show no export, the named reason and a denial audit entry. Change the mode and the revision together; show the reason `mode-changed` only and one audit entry (lead, 2026-12-05). Write a new revision after the snapshot of the open; show that no value of it is exported (lead, 2026-12-05). |
| encode or contain | The apply open reads the flags only from the stored profile revision. A flag from any other source has no effect (lead, 2026-12-05). | Give the open a job input and a branch file that claim the flag on an unflagged entry; show that the open exports only the entries flagged in the stored revision. |
| authorize at point of use | The apply start checks that the preview approval names the current head SHA. | Approve an older SHA, then push; show that the apply of the new head does not start and waits. |
| fail closed | An unknown mode, a missing or deleted profile or a read error stops the apply with an audit entry. Nothing falls back to another credential. | Make the profile read fail at the apply open; show no export, the reason `profile-unavailable` and one denial audit entry. Delete the sandbox profile between the plan and the apply; show no export and the reason `sandbox-profile-changed` (lead, 2026-12-06). |

## Diagrams

```mermaid
sequenceDiagram
participant F as Forge
participant S as Review unit service
participant E as Ephemeral unit service
participant J as Job service
F->>S: review request opened
S->>F: read the review request again
S->>E: StartForReviewRequest (head SHA)
F->>S: push
S->>J: start a plan of the review unit at the head SHA
S->>J: in the mode apply, start the apply (flagged write entries of the sandbox profile)
F->>S: review request closed or merged
S->>E: End (reason)
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Open to first plan start | 10 | seconds at p95 | one review request that matches one source unit |
| Close to destroy job start | 60 | seconds at p95 | one review unit |

## Threat model

```mermaid
flowchart TB
subgraph Forge[Forge boundary]
F[Forge host]
end
subgraph Server[Server boundary]
S[Review unit service]
E[Ephemeral unit service]
J[Job service]
end
F -->|review request events| S
S --> E
S --> J
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Forge boundary | E | A review request from a fork starts a review unit and runs its code. | fail closed | `SameRepository` compares forge IDs; a missing or failed read starts nothing. | Send a fork review request and a failed read and show no unit. |
| Forge boundary | I | The plan of a branch that is not protected reads a write credential or an unflagged entry. | limit | Decision 6: the plan asks with the access `read` and opens flagged read entries only, of the sandbox profile in the mode `apply` and of the source unit in plan-only mode. | In each mode, give the profile that the plan reads a write entry, an entry with no access and an unflagged read entry; show that the plan opens none of them. |
| Forge boundary | E | A push after a preview approval runs the apply of new code with the approval of an older SHA. | authorize at point of use | Decision 7: an approval binds to one SHA (lead, 2026-12-05). | Approve SHA A, push SHA B; show that the apply of B does not start and no entry opens. |
| Forge boundary | D | Many review requests start many review units. | limit | 20 open review units for each namespace. | Open 21 review requests and show the reason `limit`. |
| Forge boundary | E | The apply of a branch that is not protected receives a write credential that the profile owner did not flag for review units. | limit | Decision 7: the apply opens the flagged write entries of the sandbox profile only. | Give the sandbox profile an unflagged write entry, an entry with no access and a read entry flagged for untrusted previews; show that the apply opens none of them. |
| Forge boundary | E | A branch claims the flag "allowed for review-unit applies" in a file, a job input or a request field. | boundary check | The apply open reads the flag from the stored profile revision only. | Put the flag in a branch file and in the job input; show that the apply opens no unflagged entry. |
| Server boundary | E | A principal who is not the profile owner sets the flag. | authorize at point of use | The change that builds the flag refuses the write with 403 and a denial audit entry. This change reads only stored flags (lead, 2026-12-05). | In this change: an entry with a flag write that the store refused never reaches the apply. The 403 test is in the change that builds the flag. |
| Server boundary | T | The sandbox profile changes while a plan and its apply run. | fail closed | Decision 7: the apply open compares the profile revision with the plan record; a difference stops the apply with `profile-changed`. The check and the export use one read snapshot (lead, 2026-12-05). | Write a new profile revision between the plan and the apply; show no export, the reason and an audit entry. |
| Server boundary | E | The setting `reviewUnits` changes between the plan and the apply, and the apply runs with a credential that the current setting does not allow. | fail closed | Decision 7: the apply open checks `enabled`, the mode, the profile ID and the revision number in one read; a difference stops the apply with `review-units-disabled`, `mode-changed`, `sandbox-profile-changed`, `profile-changed` or `apply-entry-removed` (lead, 2026-12-05). A failed read stops it with `profile-unavailable`, and a deleted profile with `sandbox-profile-changed` (lead, 2026-12-06). | Change the setting between the plan and the apply in each of the four ways, delete the profile, and make the read fail; show that nothing is exported and that a denial audit entry is written. |
| Server boundary | I | A caller learns that a profile ID exists without `profile:read` on it. | fail closed | Decision 2: an ID the caller cannot read gets the same 422 as an unknown ID (lead, 2026-12-05). | Send an unknown ID and an unreadable ID; show the same status and the same body. |
| Server boundary | E | The profile owner removes a flagged write entry, or its flag, between the plan and the apply. | fail closed | Decision 7: the apply stops with `apply-entry-removed`, unless the current revision has no flagged write entry; then the reason is `mode-changed` (lead, 2026-12-05). Entries match by stable entry ID (lead, 2026-12-05). | Remove the entry, then the flag, between the plan and the apply, with another flagged write entry left; show `apply-entry-removed`, no export and an audit entry each time. Remove the last flagged write entry; show `mode-changed`. Replace the only flagged write entry with a new one of the same name; show `apply-entry-removed`. |
| Server boundary | R | A review unit runs plan-only and nobody sees why. | audit | The setting read, the list and the summary comment show the mode and the reason. | Read each one with no profile, with a profile with no flagged write entry, and with a deleted profile (`sandbox-profile-deleted`). |
| Server boundary | R | A review unit appears or goes with no record. | audit | Each start, end and refusal writes an audit entry with its reason. | Read the audit log after each case. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Read the review request | The forge does not answer. | The next event of the review request tries again. | No review unit; reason `forge-unavailable`. |
| Start the review unit | The name is taken up to `-9`. | No retry. | No review unit; reason `name-taken`. |
| Read the setting and the sandbox profile for the apply | The store does not answer. | No retry. The next push plans again. | No apply; reason `profile-unavailable`; audit entry (lead, 2026-12-06). |
| Open the sandbox profile for the apply | The setting, the mode, the profile or the revision changed, the profile is deleted, or the flagged write entry is gone. | No retry. The next push plans again. | No apply; reason `review-units-disabled`, `mode-changed`, `sandbox-profile-changed`, `profile-changed` or `apply-entry-removed`; audit entry. |
| End the review unit | The destroy fails. | The retries of `ephemeral-units`. | The failed state of `ephemeral-units`. |

## Change impact

- NEW packages `pkg/reviewunit` and `internal/reviewunitsvc`, with a baseline table in each dialect.
- NEW routes `GET /api/dustpan/v1/namespaces/{namespace}/review-units` and `GET/PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units`.
- The summary comment of `report-plans-on-review-request` gets a line for the review unit, with its mode and the reason of plan-only.
- The plan record of a review unit stores the mode, the reason and the pair of the sandbox profile ID and the revision number. In the mode `apply`, it is the revision of the sandbox profile that the plan read.
