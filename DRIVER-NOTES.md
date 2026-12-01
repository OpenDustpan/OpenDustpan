## Open items of job-artifact-store-redaction

Change code first. A round that changes no file outside openspec/ fails.

Tasks
- 6.1: wire Artifacts in pkg/dustpan/jobservice.go (Artifacts is nil at line 93; setJobArtifacts is at line 110). With a missing port the route stays job.unsupported. Test it.
- 6.3: the redact section of docs/guides/jobs.md and a test that runs each command. make docs-lint must pass.
- 2.1: the round-trip tables and registry files (pkg/backup/backup.go, pkg/backup/portable_tables.go, internal/servertest/roundtrips_test.go). Run the TestRoundTrips tests alone.

Guard gaps (the guard can be removed and no test fails; add a case that fails without the guard):
- pkg/job/artifactstore.go:346: the limit on the number of log chunks has no test.
- pkg/job/artifactstore.go:361 (the line after the chunk limit): the check there has no test.
- pkg/job/artifactstore.go:448: the plan ID must match the item of the redaction; no test.
- internal/api/jobs/redact.go:130: an empty or too long version ID has no test.
- internal/store/jobstore/tx.go:784: only the log and plan item kinds are allowed; no test.
- internal/store/jobstore/tx.go:790: the audit entry is validated; no test of the store layer.
- internal/store/jobstore/tx.go:833: the branch for a version that is found has no test.
- internal/store/jobstore/tx.go:884: the key scope must match the namespace of the fence; no test.
- internal/store/jobstore/tx.go:895: the key ID must match the item key; no test.
- internal/store/jobstore/tx.go:1056: the unit of the job history must match the item; no test.

Method for each gap: remove the guard, run the narrow test, see it fail, put the guard back. Never leave a removal in the code.
