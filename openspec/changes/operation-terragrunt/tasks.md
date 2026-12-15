## 0. Review

- [ ] 0.1 Resolve the proposal questions, document the contract and check dependencies against main. Record independent security review findings before wiring.

## 1. Failing tests and implementation

- [ ] 1.1 SECURITY. One invocation maps to `TestNativeTree`. Show failure on main. When the team runs three units with one authorised context, implement and verify that the system will run Terragrunt once and record separate workspace histories without a discovery job or automatic change order. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestNativeTreeDeniedAudit` for the refused variant.
- [ ] 1.2 SECURITY. Limited workspace scope maps to `TestNativeAccess`. Show failure on main. When a request targets a workspace outside the allowed set, implement and verify that the system will refuse that request without extending the grant. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestNativeAccessDeniedAudit` for the refused variant.
- [ ] 1.3 SECURITY. Partial failure maps to `TestNativePartial`. Show failure on main. When a unit fails after another commits state, implement and verify that the system will report the tool failure, retain committed state and prevent automatic replay. Remove each enforcing guard and show the test fails. Check the denial reason and audit record in `TestNativePartialDeniedAudit` for the refused variant.

## 2. Integration

- [ ] 2.1 Verify milestone 9 with real Terragrunt, OpenTofu and PostgreSQL over TLS. Retire only the discovery-specific parts of the old drafts. Verify all applicable scenarios through the real adapters and the server. Record revisions and evidence in the PR.
- [ ] 2.2 Verify the API and console agree on each result. Document the examples in the runner guide, have an operator try them and record the feedback. Run `make check` with zero findings.
