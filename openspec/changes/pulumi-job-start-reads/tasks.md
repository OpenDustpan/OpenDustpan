# Tasks

- [x] 1.1 SECURITY. The rule of job tokens names the organization of the job. Check: `TestJobTokenStartupRead`.
- [x] 1.2 SECURITY. `GET /api/user` answers a job token with its job and its organization only, and writes a denied audit entry for each refusal. Check: `TestJobTokenReadsItsOrganization`, `TestPrincipalWithOneJobMarkGetsNoPersonAnswer`, `TestJobStartupAnswerKnowsOnlyItsPaths`.
- [x] 1.3 The API of a job lists the read. Check: `TestGetJobShowsTheTokenLimit`.
- [x] 1.4 The server tells a job token nothing about its starter, for a starter who can read two organizations. Check: `TestJobTokenRunsPulumi`.
- [x] 1.5 SECURITY. `GET /api/user/organizations/default` answers a job token with the organization of its job only. Check: `TestJobTokenReadsItsDefaultOrganization`, `TestJobTokenRunsPulumi`.
- [x] 1.6 The user documentation lists the read. Check: `make docs-lint`.
