## Why

**Persona: operator.** An operator sets `access.installationGrantsReachNamespaces` to `false` so that a grant on the installation does not reach the namespaces.

No test checked that the cover check inside the write transaction of a member add obeys this setting. A change that made the reach reader of that check read `true` (`w.reach.Settings = FixedSettings(true)`) passed all the tests of `pkg/access`. The check of the service before the write refused the add, so the tests did not see the check in the transaction alone.

## What Changes

- A table-driven test runs only the cover check of the transaction, through the `AddMember` method of the store, with the setting `true` and with the setting `false`. The caller holds grants on the installation only. The group holds `token-manager` on an installation service whose reach holds the namespace `acme`. With `false`, the check must refuse with the escalation error, and the group must have no member.
- No product behavior changes. No spec names this test.

## ADR check

No ADR applies. The change touches a test only.

## Open questions

none
