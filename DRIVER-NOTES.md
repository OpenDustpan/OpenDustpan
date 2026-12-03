## Open item of job-artifact-store-redaction: task 6.3 only

Change code first. A round that changes no file outside openspec/ fails.

Task 6.3 says: "Update the redact section of docs/guides/jobs.md: read the version ID, redact, read the log, read the audit entry, and what stays. A test runs each command." The section "## Redact a log" is written. What is missing: no test runs each command of the section.

Facts:
- e2e/docs_commands_test.go:320 TestDocsJobsRedactSectionNamesRealRoutes only checks that the section text holds the route strings. It does not run a command.
- docs/commands-checked-pages.txt is empty on purpose (no page runs yet), so TestDocsCommandsRealPages (e2e/docs_commands_test.go:209) skips. Do not add jobs.md to that list unless every block of the page runs as written.
- The blocks of the section are curl commands with $TOKEN, $SERVER, {namespace} and {job_id} as placeholders.

What to do: add one test in e2e/ (build tag e2e, as e2e/job_log_redaction_test.go) that starts a server as that file does, takes each command of the section "Redact a log" from docs/guides/jobs.md (read the file; do not copy the commands), fills the placeholders with the real values of the test (server URL, token, namespace, job ID, version ID), runs each command with the real HTTP client or with curl, and checks the status and the fields that the page names (log id, redactedVersion, matches, the marker [redacted], the audit entry). A change to a command in the page must fail the test. Do not change the code of the server. Run: go test -tags e2e -count=1 -run <your test> ./e2e/ (PostgreSQL is available through DUSTPAN_TEST_POSTGRES_URL). make docs-lint must pass.
