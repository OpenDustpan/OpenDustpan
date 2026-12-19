## Why

**Persona: operator.** An operator reads the decisions to learn how long a temporary administrator works.

ADR 245 decision 10 says that a record and its token end 24 hours after the create. The project owner decided on 18 October 2026 (item 21.6): "The session limit is 1 hour, as a setting." Main already applies the owner decision, so the text of the ADR contradicts the code.

Evidence:

- `pkg/tempadmin/session_limit.go:16`: `const SettingSessionLimit = "tempadmin.session-limit"`; `:21`: `DefaultSessionLimit = time.Hour`; `:23` and `:26`: the range is 1 millisecond to `Lifetime` (24 hours).
- `pkg/tempadmin/session_limit.go:83`: `RecordEnd` returns `at.Add(min(limit, policyMax, Lifetime))`.
- `pkg/tempadmin/session_limit.go:89`: `LimitChange` puts the limit in seconds into the audit entry of a create. `pkg/accesstoken/host.go:251` and `:289` use both.
- The declaration of the setting says "A running record keeps its end time" and marks a longer limit as weaker (`ReducesSecurity`), so a longer limit needs a fresh authentication.
- `docs/guides/host-recovery.md:82` documents the setting.
- The archived change `add-one-generic-settings-api` (issues #897 and #952) shipped the key. It carried the amended text of decision 10 for the owner in its pull request, and no ADR held it.

## What Changes

- A new ADR 425 records the owner decision and changes ADR 245 decision 10.
- ADR 245 gets the reverse "Changed by" item. `make adr-index` and `make adr-decisions` regenerate `docs/adr/INDEX.md` and `.repowise/decisions.yaml`.
- No code and no behavior change.

## ADR check

- ADR 245 decision 10 (not owner-tagged): "A record and its token end at the same time: 24 hours after the create, or the maximum of the token policy when that is shorter." ADR 425 changes it with the decision of the owner.
- ADR 306 decision 1 records the same owner words ("session limit 1 hour, as a setting") for the break-glass session of ADR 70. It does not touch ADR 245.

## Open questions

Open questions: none. Considered: "Did the owner accept the 1 hour setting?" Yes: item 21.6 of 18 October 2026, quoted in issue #952 and in ADR 306 decision 1, and the owner decision of 13 November 2026 quoted in the archived change. "Does the ADR add a decision?" No: each decision of ADR 425 describes the owner rule as main applies it.
