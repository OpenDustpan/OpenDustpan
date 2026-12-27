## 0. Before the code

- [x] 0.1 Get the answers to the open questions of the proposal and write "none" with the answers. Check: the section "Open questions" says "none".
- [x] 0.2 Read each fact of "What main already does" on the current main, and record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add the parser cases in NEW file `pkg/profile/entry_access_test.go`: each value of the access, each flag on each access, a flag on a plain value, a bad ID, one ID two times, base64 that is not canonical, a flagged block that reads an import, another block or a write secret, each directly and through an expression, and the apply flag on a block. Check: `go test ./pkg/profile -run TestEntryAccess` fails on main.
- [x] 1.2 Add the comparison cases in NEW file `pkg/profile/profiletest/entry_guard_service_test.go`: set, clear, removal, rename, move, a copied `$sealed` text, a `$sealed` text of an older revision, swapped IDs, a new `$secret`, an import with a flag, an expression that reads a write secret, a path under another expression that reads one, a changed login block, a changed path that the block reads, a document before with no IDs that needs `profile:open`, a change that breaks both rules, and a rollback and a tag move with the same secrets, IDs and accesses that need only `profile:write`. Check: `go test ./pkg/profile/profiletest -run 'TestSaveBindsSecretsAndFlags|TestMoves|TestTagMadeAgain|TestImportBringsNoFlag|TestSaveOverNoIDs|TestAllowedWithWriteOnly|TestSealedTextComesBack'` fails on main.
- [x] 1.3 Add the handler cases in NEW file `internal/api/profile/entry_access_test.go`: the fields of a read, the warning, and each error with its code. Check: `go test ./internal/api/profile -run TestEntryAccess` fails on main.

## 2. Build

- [x] 2.1 Add the entry keys, the block fields and their checks to `pkg/profile/document_check.go` and `pkg/profile/document.go`. Each check has a removal test in 1.1. A read of a stored document runs the same checks. Check: 1.1 passes.
- [x] 2.2 Write the IDs at the save and refuse an unknown or repeated ID, in NEW file `pkg/profile/entry_id.go`. The removal test saves the ID of another profile. Check: the ID scenarios pass.
- [x] 2.3 Add `flagChanges` and `ErrFlagChange`, and add the access to `RoutingChanges`, which ignores `$id`. Bind each stored secret to its ID and access. Ignore `$id` and the block `id` in the text comparison. Call one shared function from `pkg/profile/service.go`, `pkg/profile/service_tags.go` and `pkg/profile/service_retract.go`. For each of the five callers (create, save, rollback, tag move, and a retract for the routing part), a removal test fails without the guard, and a test reads the denied audit entry. Check: 1.2 and the service tests pass.
- [x] 2.3a Give each value of an expression the access of its reads, with one function for the read of a revision and the open, in `pkg/profile/open_merge.go` and `pkg/profile/open_resolve.go`, and drop the flags of an import. Show the access of an expression, `none` and `unknown` in a read of a revision, in `pkg/profile/service.go`. Check: the scenarios of both requirements pass.
- [x] 2.3b Add `MissingIDs` to `RoutingError` and the sentence about the `$id` line to the answer. Keep a regression test: an open of a person gives every entry, as on main. Check: a handler test reads the message, and the open test passes.
- [x] 2.4 Write one audit entry for each flag that is set or cleared, in the transaction of the write. Check: a service test reads the entries.
- [x] 2.5 Add the code `profile.flag-change-needs-manage` to `internal/errcode/catalog_profile.go`, the fields to `internal/api/profile/handlers.go`, and generate the API description again. Check: 1.3 passes and `make generate` changes nothing.
- [x] 2.6 Add the terms "Entry access", "Entry ID" and "Review-unit-apply flag" to `GLOSSARY.md`, and add the key names to "Untrusted-preview flag". Check: `make docs-lint` passes.

## 3. Done

- [x] 3.1 Add the keys, the rules, the errors, the roles that can change a flag and the note about a document in Git to `docs/reference/profiles-api.md`. The page says that `$access` limits plans and applies when a job can open a profile, and that a person with `profile:open` sees every secret. The page and a new file in `docs/release-notes/unreleased/` name the actions that now need `profile:open`: a rollback or a tag move to another value of a secret, a new tag on a revision with a secret, a save of a sealed secret without its ID, the first change of a profile with no IDs, and a retract that moves a tag to another access. Check: `make docs-lint` passes.
- [x] 3.2 Add an e2e step to the profiles step in `e2e/`: save two accesses, read the IDs, set a flag as a manager, and show the 403 of a writer. Check: `make e2e` passes for that step on both stores.
- [x] 3.3 Run the usability check from the docs page alone, and run `make check`. Check: zero findings. Confirmed by: CI (the agent runs the usability check and the fast checks).
