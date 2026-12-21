## 1. Attachments: port and stores

- [ ] 1.1 `NewAttachment` checks each field. Removal test: `TestNewAttachment`, one row for each rule. Check: `go test -run TestNewAttachment ./pkg/profile/`.
- [ ] 1.2 `profiletest.RunAttachments` with the memory store before the adapters: merge order, a unit that moves to another collection, both conflicts, the limit, an unknown object, a profile of another namespace, a stale fence, a stale version. Check: `go test -run TestMemoryAttachments ./pkg/profile/profiletest/`.
- [ ] 1.3 SQLite and PostgreSQL: the table in both baselines, `backup.Tables`, the portable spec, the purge of a unit and the delete of a collection. Check: `TestAttachmentConformance` and `TestBackupConformance` on both.
- [ ] 1.4 A delete of a profile with an attachment returns `profile.ErrInUse` and names the object. Check: a `profiletest` case on both stores.

## 2. Attachments: service, API and docs

- [ ] 2.1 The action `profile:attach` in the catalog of actions, and in the role that holds `namespace:admin`. Check: `go test ./pkg/access/ ./pkg/identity/`.
- [ ] 2.2 Attach, re-authorize and detach check each action. Removal and denial entry test: `TestAttachAuthority`. Check: `go test -run TestAttach ./pkg/profile/profiletest/`.
- [ ] 2.3 The five routes, with the route test and `make clients-check`. Removal test: `TestAttachHostile`. Check: `go test -run 'TestAttach|TestRoutes' ./internal/api/profile/`.
- [ ] 2.4 `docs/reference/profiles-api.md` lists the routes and the errors. Check: `make docs-lint`.
- [ ] 2.5 An e2e step attaches, lists, re-authorizes and detaches. Check: `go test -tags e2e -run TestProfilesAPI ./e2e/`.

## 3. Job start

- [ ] 3.1 The planner fixes each profile and each profile that it reads. A job on an unprotected ref with an attachment fails with `job.ErrSecretsWithheld`. Removal and denial entry test: `TestPlanProfiles`. Check: `go test -run TestPlanProfiles ./pkg/dustpan/`.
- [ ] 3.2 The jobs API shows `profiles` with the name, the ID and the revision. Check: `go test ./internal/api/jobs/`.
- [ ] 3.3 A profile that a job which has not ended reads cannot be deleted. Check: a `profiletest` case on both stores.

## 4. Open and delivery

- [ ] 4.1 `Service.OpenForJob` reads the pins, checks the authority and writes the audit entry with the job, the phase and the unit. Removal and denial entry test: `TestOpenForJob`. Check: `go test -run TestOpenForJob ./pkg/profile/profiletest/`.
- [ ] 4.2 The credentials route answers the files, the variables and the values for a step of the role `tool` only. Removal and denial entry test: `TestCredentialsProfileHostile`. Check: `go test -run TestCredentials ./internal/api/runnerapi/`.
- [ ] 4.3 The launcher masks, writes and passes them, and `refuseStep` no longer refuses a profile. Removal test: `TestProfileDelivery`. Check: `go test ./pkg/launcher/...`.

## 5. The exit step

- [ ] 5.1 The e2e step with the real runner and OpenTofu, on SQLite and PostgreSQL: a plan reads a variable, a file and a secret of its profile; the job log holds no secret; a new revision changes the next job and not the job that ran. Check: `go test -tags e2e -run TestProfileInRunnerJob ./e2e/`.
- [ ] 5.2 `docs/guides/profiles-in-jobs.md`, with the warning that the code of the unit can read each value. Check: `make docs-lint`, and the usability walk from the page alone.
- [ ] 5.3 `GLOSSARY.md`: "Profile attachment" and "Attachment authority", each with its _Avoid_ line. Check: `make docs-lint`.
