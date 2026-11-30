## Confirmed by the driver
- Operator instruction 3 (before implement): If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Rounds 1 and 2 are committed on the branch: the docs page, the docs e2e test, the e2e refusal cases of task 2.3 and task 3.1. Task 3.1 now names only the files that change. Finish the open tasks that an agent can do: task 2.3 (run the e2e test TestRegistryTofuInit with the e2e tag on SQLite and on PostgreSQL), task 3.1 (tick it when its check passes) and the fast checks of task 4.3. Do not put a URL with user info in any file or commit, also not as an example: describe it in words. Do not use rtk, set, read, mv, cp or sed -i. Run one plain command in each tool call. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Rounds 1 and 2 are committed on the branch: the docs page, the docs e2e test, the e2e refusal cases of task 2.3 and task 3.1. Task 3.1 now names only the files that change. Finish the open tasks that an agent can do: task 2.3 (run the e2e test TestRegistryTofuInit with the e2e tag on SQLite and on PostgreSQL), task 3.1 (tick it when its check passes) and the fast checks of task 4.3. Do not put a URL with user info in any file or commit, also not as an example: describe it in words. Do not use rtk, set, read, mv, cp or sed -i. Run one plain command in each tool call.
- 4.1: confirmed by the driver: make docs-lint
- 0.1: confirmed by the driver: the notes hold the section for the pull request body
- 4.2: confirmed by the driver: the notes hold the section for the pull request body
- Operator instruction 2 (before implement): If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Round 1 of this change is committed on the branch (docs page, docs e2e test, e2e refusal cases of task 2.3). Task 3.1 now names internal/servertest/servertest.go: do task 3.1 as it now reads in tasks.md, then the open tasks of 4.x that an agent can do. Do not use rtk. If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code. Round 1 of this change is committed on the branch (docs page, docs e2e test, e2e refusal cases of task 2.3). Task 3.1 now names internal/servertest/servertest.go: do task 3.1 as it now reads in tasks.md, then the open tasks of 4.x that an agent can do. Do not use rtk.
- Ladder round 2: step 4, implementer claude opus, reviewer claude haiku (gates: gates failed (scope: the change edits only files that its tasks or design name, unit tests (short, no database)))
- Operator instruction 1 (before implement): If a reviewer asks for a change outside these items, record it in DRIVER-NOTES.md as a follow-up and do not implement it. Never leave a removal mutation in the code.

- Ladder round 1: step 3, implementer claude sonnet, reviewer claude haiku (start)

## Confirmed against the code
- SameContent decides republish equality: pkg/registry/registry.go:408 (`Release.SameContent`). H1 field on `registry.Archive`: pkg/registry/registry.go:247.
- The publish path compares the existing release with SameContent: internal/registry/service/publish.go:323.
- The SQLite adapter compares the stored release with SameContent: internal/store/sqlite/registry.go:137.
- The publish request carries the protocols list: internal/api/registry/handlers.go:55 (`Protocols []string`).
- Registrystore encodes archives for storage: internal/store/registrystore/registrystore.go:110 (`EncodeArchives`, with the H1 member at :105).

## Differences from main
- Line numbers moved because the change itself edited these files: SameContent is at pkg/registry/registry.go:408 (spec: 397), the publish compare is at internal/registry/service/publish.go:323 (spec: 307), `EncodeArchives` is at registrystore.go:110 (spec: 109). No behavior differs.

## For the pull request description
- Task 2.3: two e2e refusal cases added to `refuseHostileReleases` (via `refuseUnsafeReleases`) in e2e/registry_test.go: protocols 6.0 against manifest 5.0 gives 400 registry.invalid, and a zip with a `../` entry gives 400 registry.bad-archive. The version list stays at 1.0.0. `go test -tags e2e -run '^TestRegistryTofuInit$' ./e2e` passed on SQLite and PostgreSQL (OpenTofu 1.10.10, 1.11.14, 1.12.12).
- Task 3.1: `explicitStoreOptions` in internal/servertest/servertest.go now gives `dustpan.WithRegistry(store.Registry(), store.RegistryKeys())`, as pkg/dustpan/builtin_stores.go:404 does. The flow "registry publish" is in internal/servertest/roundtrips_test.go with budget 14 (measured 14 on PostgreSQL; `go test -run TestRoundTripsOfRequests ./internal/servertest` passes). The check names these two files only, and both change in this pull request.
- Task 4.1: docs/guides/registry-publish.md and e2e/h1_hash_provider_archive_registry_docs_test.go (`TestRegistryPublishGuideCommands`, passed on SQLite and PostgreSQL). The test found that a refused publish removes the uploaded files, so the guide tells the reader to upload the files again before the second publish. `make docs-lint` reports nothing for the new page.
- Task 4.3 fast checks: `go build ./...`, `golangci-lint` on the touched packages, `make subtestcheck`, `make semgrep` and `make docs-lint` report nothing.
- Not done here: 4.2 (usability run-through by a person), 4.3 (`make check` runs in CI).

## Actions for a person
- Run the usability check of task 4.2: a namespace administrator publishes and runs `tofu init` from docs/guides/registry-publish.md alone, and the transcript goes into the pull request body.
