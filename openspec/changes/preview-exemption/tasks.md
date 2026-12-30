## 1. Restored acceptance from 8e4836437

- [ ] 1.13 SECURITY. Scoped exemption maps to `TestPreviewExemption`. Show failure on main. When a verified actor matches the trusted exemption, implement and verify that the system will waive only that requirement and record the rule and actor while retaining wider requirements. Remove each enforcing guard and show the test fails. Check the audit record of "Uncertain actor" in `TestPreviewExemptionDeniedAudit`.
- [ ] 1.14 SECURITY. Exemption with an unflagged entry maps to `TestPreviewExemptionUnflagged`. Show failure on main. Remove the rule that an exemption waives one rule only and show the test fails. Check the wait reason and audit record in `TestPreviewExemptionUnflaggedDeniedAudit`.
- [ ] 1.15 SECURITY. Uncertain actor maps to `TestPreviewExemptionActor`. Show failure on main. Send a mixed-author head, a forged commit author and an unlinked forge account straight to the actor check. Remove the check and show the test fails. Check the wait reason and audit record in `TestPreviewExemptionActorDeniedAudit`.
- [ ] 1.16 Missing reason or expiry choice, No expiry and Expiry map to TestRecord and TestLifetime. Remove each validation and time guard. Check refusal audit with TestExemptionWriteDeniedAudit and visible fields with TestExemptionAPI.

## 2. Live acceptance still open

- [ ] 2.1 Add authorized creation, list and revocation, with fenced storage on both stores. TestExemptionWrite and TestExemptionWriteDeniedAudit must catch each removed check, restored rows, stale authority and cross-namespace disclosure.
- [ ] 2.2 Resolve the complete pusher set, current links, class, trusted rule and independent checks again before protected reads, writes and dispatch. Cover manual, scheduled, background and retry paths. Remove each guard in TestPreviewExemptionRecheck and verify TestPreviewExemptionRecheckDeniedAudit. Check one scoped record and no side effects on refusal.
- [ ] 2.3 Persist the principal, rule, reason, creator, time and expiry in the API and audit. TestExemptionDelivery checks durable advance notice and one lapse across retries and downtime.
- [ ] 2.4 TestExemptionAPI and an end-to-end usability check cover the date suggestion, prominent no expiry, reason, docs and refusal text. Run make check.

### Remaining implementation for 2.1

- [ ] Connect the protected management service to both stores. Bind the clock, actor, scope and operation to current authorization. Add scoped denial audit and tests on real handlers. Keep the API, delivery, dispatch and retry work in 2.2 through 2.4 open.
