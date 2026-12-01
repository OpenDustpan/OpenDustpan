## Open items of job-artifact-store-redaction

Change code first. A round that changes no file outside openspec/ fails.

Tasks
- 6.1: wire Artifacts in pkg/dustpan/jobservice.go (Artifacts is nil at line 93; setJobArtifacts is at line 110). With a missing port the route stays job.unsupported, and the answer is 422 (the Check of task 6.1 says 422). Test it: 200 with the store, 422 job.unsupported without a blob store.
- 6.3: the redact section of docs/guides/jobs.md and a test that runs each command. make docs-lint must pass.
- 2.1: the round-trip tables and registry files (pkg/backup/backup.go, pkg/backup/portable_tables.go, internal/servertest/roundtrips_test.go). Run the TestRoundTrips tests alone.

Guard gaps still open (the guard can be removed and no test fails; add a case that fails without the guard), all in internal/store/jobstore/tx.go:
- :784: only the log and plan item kinds are allowed; no test.
- :790: the audit entry is validated; no test of the store layer.
- :833: the branch for a version that is found has no test.
- :895: the key ID must match the item key; no test.
- :1056: the unit of the job history must match the item; no test.

Method for each gap: remove the guard, run the narrow test, see it fail, put the guard back. Never leave a removal in the code. The guards at pkg/job/artifactstore.go (chunk limit, plan ID), internal/api/jobs/redact.go (version ID) and tx.go:884 already have tests.
