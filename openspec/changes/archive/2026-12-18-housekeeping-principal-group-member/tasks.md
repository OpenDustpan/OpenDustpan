## 1. Refuse the membership of a housekeeping principal

- [x] 1.1 SECURITY. The rule `principal.RefuseHousekeepingMember` on the ID prefix and the subject prefix, in any case. Check: `TestRefuseHousekeepingMember` (fails with either prefix check removed).
- [x] 1.2 SECURITY. The SQLite and PostgreSQL stores refuse the write in its transaction and write nothing. Check: the conformance case `a member add of a housekeeping principal is refused and writes nothing` (fails on each dialect with the guard removed).
- [x] 1.3 SECURITY. The service refuses before the store write and writes one denied entry. Check: `TestServiceRefusesHousekeepingMember` (fails with the guard removed). The service writes the denied entry of a store refusal: `TestServiceAuditsStoreRefusalOfHousekeepingMember` (fails with the branch removed).
- [x] 1.4 SECURITY. The route refuses the ID of the request with `400` `principal.reserved-subject` and one denied entry. Check: `TestAddMemberOfAHousekeepingPrincipalIsDenied` (fails with the guard removed).
- [x] 1.5 The guide `docs/guides/principals-and-groups.md` names the refusal. Check: `make docs-lint` passes.
