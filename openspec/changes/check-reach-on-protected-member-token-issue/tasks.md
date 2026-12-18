## 0. Confirm against the code

- [x] 0.1 Verify the archived prerequisite, the live membership spec and the token call paths. Record differences in the pull request.

## 1. Tests

- [x] 1.1 Test the recipient exclusion, independent paths and self-issue. Remove the exclusion in a test overlay and verify the failures.
- [x] 1.2 Test the service, HTTP refusal and audit, and the check in both store adapters for creation and rotation.

## 2. Implementation

- [x] 2.1 Check protected groups in the token service and the write transaction. Keep ordinary reach and authorization.
- [x] 2.2 Check the account administrator against the operator roles. Keep the existing catalog description.

## 3. Verification

- [x] 3.1 Drive the installation API with a fresh session on both stores. Test a personal token with fresh authentication enabled. Update the guides.
- [ ] 3.2 Drive a successful issue with a personal token or the OpenTofu CLI. A stored token cannot supply a fresh sign-in. The CLI has no installation token issue command.
- [ ] 3.3 Drive a namespace principal in a protected group through the API. Namespace principals cannot join groups. The walker test covers the namespace edge.
- [ ] 3.4 Run the full end-to-end matrix and confirm `make check` with zero findings.
