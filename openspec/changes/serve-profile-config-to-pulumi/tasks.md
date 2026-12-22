## 1. The service

- [ ] 1.1 `ParsePulumiImports` takes 1 to 32 texts and refuses each other list. Removal and hostile test: `TestParsePulumiImports`. Check: `go test -run TestParsePulumiImports ./pkg/profile/`.
- [ ] 1.2 `CheckForPulumi` and `OpenForPulumi` for a principal: the merge in list order, `profile:open` on each profile before its secret is opened, the never-store refusal, a text that an expression makes from a secret. Removal and denial entry test: `TestOpenForPulumi`. Check: `go test -run 'TestOpenForPulumi|TestCheckForPulumi' ./pkg/profile/profiletest/`.
- [ ] 1.3 The pin of a job keeps the tag of the attachment, and `NewProfilePin` checks it. Removal test: `TestNewProfilePin`. Check: `go test ./pkg/job/...`.
- [ ] 1.4 `OpenForPulumi` for a job: each row of the table "An import of a job", the authority, a retraction, and empty variables and files. Removal and denial entry test: `TestOpenForPulumiJob`. Check: `go test -run TestOpenForPulumiJob ./pkg/profile/profiletest/`.

## 2. The session of a job

- [ ] 2.1 `JobOwner`, the check in `NewSession`, both baselines and the conformance suite. Hostile cases: a principal with the subject of a job, another job, an unknown kind. Removal test: `TestNewSession` and the suite of `profile.Sessions`. Check: `TestProfileConformance` on both stores.
- [ ] 2.2 `ReadPulumiSession` checks the owner, the phase, the live job, each authority and each grant again, and deletes the session on a denial. A failed read of the store deletes nothing. Removal and denial entry test: `TestReadPulumiSession`. Check: `go test -run TestReadPulumiSession ./pkg/profile/profiletest/`.

## 3. The routes

- [ ] 3.1 The three routes, with the check before the handler and the limits of the body. Removal and denial entry test: `TestEnvironmentRoutesHostile`. Check: `go test -run 'TestEnvironment|TestRoutes' ./internal/api/pulumi/`.
- [ ] 3.2 Golden test of the answer, and of each refusal with no `diagnostics`. Check: `go test -run TestEnvironmentAnswers ./internal/api/pulumi/`.
- [ ] 3.3 The limit of a job token lists the two actions of the routes, so the field `tokenLimit` of the job shows them. Removal test: `TestJobTokenRule`. Check: `go test ./pkg/identity/ ./pkg/jobtoken/`.

## 4. The CLI and the documentation

- [ ] 4.1 `TestPulumiReadsProfile` runs `config`, `config --open`, `config get`, `preview` and `up` with each CLI of the matrix. It checks that the config reaches the program, that the output and the exported state hold no secret, and that a caller with no grant gets exit 1 and the message. Check: `go test -tags e2e -run TestPulumiReadsProfile ./e2e/`.
- [ ] 4.2 `TestPulumiJobReadsProfile` runs the CLI with a job token: the fixed revision after a new save, the next job with the new revision, a profile that is not attached, and no variables or files. Check: `go test -tags e2e -run TestPulumiJobReadsProfile ./e2e/`.
- [ ] 4.3 `docs/guides/profiles-in-pulumi.md` with each command and each error, and a link in `docs/guides/profiles-in-jobs.md`. Check: `make docs-lint docs-commands-check`.
- [ ] 4.4 A usability check of the guide by a person or an agent that did not write it. The pull request holds the notes.
