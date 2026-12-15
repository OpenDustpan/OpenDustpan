## 0. Review

- [ ] 0.1 Resolve the proposal questions, document the contract and check dependencies against main. Record independent security review findings before wiring.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. Sandbox only maps to `TestSandboxRead`. Show failure on main. When a proposed image runs in sandbox mode, implement and verify that the system will use only flagged sandbox read entries and never start an apply. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSandboxReadDeniedAudit` for the refused variant.
- [ ] 1.2 SECURITY. No fallback maps to `TestSandboxMissing`. Show failure on main. When the sandbox profile disappears, implement and verify that the system will refuse the preview without opening the source profile. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSandboxMissingDeniedAudit` for the refused variant.
- [ ] 1.3 SECURITY. Close review maps to `TestSandboxClose`. Show failure on main. When the review closes during execution, implement and verify that the system will cancel active work and reconcile cleanup through the existing review-unit lifecycle. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestSandboxCloseDeniedAudit` for the refused variant.

## 2. Integration

- [ ] 2.1 Follow-up only. Check ephemeral-units and review-units-for-review-requests including their gates. Do not block ordinary previews. Verify all applicable scenarios through the real adapters and the server. Record revisions and evidence in the PR.
- [ ] 2.2 Verify the API and console agree on each result. Document the examples in the runner guide, have an operator try them and record the feedback. Run `make check` with zero findings.
