## 1. Attachments: port and stores

- [x] 1.1 `NewAttachment` checks each field. Removal test: `TestNewAttachment`, one row for each rule. Check: `go test -run TestNewAttachment ./pkg/profile/`.
- [x] 1.2 `profiletest.RunAttachments` with the memory store before the adapters: merge order, a unit that moves to another collection, both conflicts, the limit, an unknown object, a profile of another namespace, a stale fence, a stale version. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 1.3 SQLite and PostgreSQL: the table in both baselines, `backup.Tables`, the portable spec, the purge of a unit and the delete of a collection. Check: `TestProfileConformance` and `TestBackupConformance` on both.
- [x] 1.4 A delete of a profile with an attachment returns `profile.ErrInUse` and names each object that the caller may read. Check: a `profiletest` case on both stores.

## 2. Attachments: service, API and docs

- [x] 2.1 The action `profile:attach` in the catalog of actions, and in the role that holds `namespace:admin`. Check: `go test ./pkg/access/ ./pkg/identity/`.
- [x] 2.2 Attach, re-authorize and detach check each action. A caller with no principal record is refused. Removal and denial entry test: `TestAttachAuthority`. Check: `go test -run TestAttach ./pkg/profile/profiletest/`.
- [x] 2.3 The five routes, with the route test and `make clients-check`. Removal test: `TestAttachHostile`. Check: `go test -run 'TestAttach|TestRoutes' ./internal/api/profile/`.
- [x] 2.4 `docs/reference/profiles-api.md` lists the routes and the errors. Check: `make docs-lint`.
- [x] 2.5 An e2e step attaches, lists, re-authorizes and detaches. Check: `go test -tags e2e -run TestProfilesAPI ./e2e/`.

## 3. Job start

- [x] 3.1 `Service.FixForUnit` pins each attachment, each import by ID, and refuses each row of the table "Refusals at job start". Hostile cases: a moved tag, an import made again, a retracted import, 65 revisions, `merge: false`, `profiles[...]`, one variable from two files, a secret below a computed map, and a final value that arrives on two paths (this one passes). Removal and denial entry test: `TestFixForUnit`. Check: `go test -run TestFixForUnit ./pkg/profile/profiletest/`.
- [x] 3.2 `StartOnce` calls the profile port after `fixServerFacts` and `authorize`. It refuses an unprotected ref, a commit, another connection, another repository and pins of the planner. The rule is in `docs/reference/code-rules.md`. Removal and denial entry test: `TestStartProfiles`. Check: `go test -run TestStartProfiles ./pkg/job/`.
- [x] 3.3 The jobs API shows `profiles` with the name, the ID and the revision. `Spec.Profile`, `DefaultedProfile` and the field `profile` go. Check: `go test ./internal/api/jobs/ ./pkg/job/...`.
- [x] 3.4 A profile that a job which is not terminal reads cannot be deleted, and `InUseError.Jobs` names the job. A delete between the pins and the create fails the start. A canceled job, a damaged one too, no longer blocks the delete. Check: `jobtest` cases on both stores.
- [x] 3.6 An enforced gate at `profile.open` refuses the start: on the scope chain of the unit. An unreadable gate refuses too, and evaluate mode passes. Removal and denial entry test: `TestJobProfilesGates`. Check: `go test -run TestJobProfilesGates ./pkg/dustpan/`.
- [x] 3.7 A write of the unit settings that changes the location of a covered unit needs the actions of an attach on each profile that covers the unit. `unit_settings` keeps `approved_connection` and `approved_repository` in both baselines, in the backup and in the portable backup, and `CheckLocation` compares them. The settings API and the audit entry show them. A location that a test writes to the store with no approval, and a restored row without one, refuse the start. Task 4.1 has the same check for the open. Removal and denial entry test: `TestLocationOfCoveredUnit`, which runs the attack through HTTP: PUT, bulk PUT, DELETE, a collection, a namespace, an import, a first location, and a new default connection. Check: `go test -run TestLocationOfCoveredUnit ./pkg/dustpan/`.
- [x] 3.5 The wiring in `pkg/dustpan`: the adapters of the profile port and of the authority reader. A nil port refuses the start of each job (fail closed). `internal/api/jobs` answers each new error with the code of the refusal table. Check: `go test ./pkg/dustpan/ ./internal/api/jobs/`.

## 4. Open and delivery

- [x] 4.1 `Service.OpenForJob` reads the pins, checks the location against the settings of the unit, the ref against the protected branches, the enforced gates, the authority, the retraction and the refusal table again, and writes the audit entry with the job, the phase and the unit before it answers. Removal and denial entry test: `TestOpenForJob`, with a failing audit store, a secret below a computed map, and 193 mask forms. Check: `go test -run TestOpenForJob ./pkg/profile/profiletest/`.
- [x] 4.2 `profile.CheckRunVariable`, with one hostile row for each name and prefix of the rule. Check: `go test -run TestCheckRunVariable ./pkg/profile/`.
- [x] 4.3 The credentials route opens before it issues the token, and answers a step of the role `tool` only. It takes the job from the live claim, and checks both again after the open. A test ends the claim during the open. Removal and denial entry test: `TestSessionCredentialsProfile`. Check: `go test -run TestSessionCredentials ./internal/api/runnerapi/`.
- [x] 4.4 The launcher masks, writes and passes them, checks each variable again, and `refuseStep` no longer refuses a profile. `AssignmentVersion` rises, with its rows in `TestAssignmentVersionFields`. Removal test: `TestProfileDelivery`. Check: `go test ./pkg/launcher/... ./pkg/runner/...`.
- [x] 4.5 `tofuplan.MarkTexts` sets the marks on the readable plan. Removal tests: `TestMarkTexts…`. Check: `go test -run MarkTexts ./internal/tofuplan/`.
- [x] 4.6 The launcher calls it before the upload of the readable plan, and fails the phase when it has no texts after a restart. Check: `go test ./pkg/launcher/run/`, and the summary of a person with the role `planner` in `TestProfileInRunnerJob`.
  - A readable plan that the launcher cannot mark fails the phase. The error names the step, the cause and the way out: make the readable plan with a program (`args`), or remove the `plan-display` output from the block. While the output of a block has no `args`, the error names only the second way.
  - An error for a plan above a limit names the limit and the way out: fewer resources in one workspace.
  - The change that raises `PhaseVersion` and lands second sets the next number by hand, and adds a row to `internal/api/runnerapi/assignment_version_test.go`. Git shows no conflict there.
- [x] 4.8 SECURITY. The start and the open refuse a variable of OpenTofu that needs a secret with an access. Removal test: the check. Check: `go test -run "Access" ./pkg/profile/...`.
- [x] 4.7 SECURITY. The phase decides which secrets the open decrypts, and the open leaves out each export that needs another one and names it in the audit entry. Removal tests: the filter before the decrypt, the check in the evaluator, and each check of an unknown value at the delivery. Check: `go test -run "Access|Phase|Withh|WriteSecret" ./pkg/profile/...`.

## 5. The exit step

- [x] 5.1 The e2e step with the real runner and OpenTofu, on SQLite and PostgreSQL: a plan reads a variable, a file and a secret of its profile; the job log holds no secret; a new revision changes the next job and not the job that ran. Check: `go test -tags e2e -run TestProfileInRunnerJob ./e2e/`.
- [x] 5.2 `docs/guides/profiles-in-jobs.md`, with three warnings: the code of a protected branch and a holder of `unit:define-steps` can read each value; an attachment on a namespace refuses each plan of an unprotected branch in it; a drift check follows the same rules. The page also says that an attachment on a namespace gives its values to each unit of it, also to a unit that is made later. It also names the rule about another connection or repository, and its limit after a rename of a repository. It has these warnings about the code location too: a person who can make a unit in an attached collection reaches the values, and can set the first location of a unit of the collection that has none; a holder of `namespace:manage-runners` can protect a branch; read the locations of the units before an attach and after it, and before a move into an attached collection. Check: `make docs-lint`, and the usability walk from the page alone.
- [x] 5.3 `GLOSSARY.md`: "Profile attachment" and "Attachment authority", each with its _Avoid_ line. Check: `make docs-lint`.
