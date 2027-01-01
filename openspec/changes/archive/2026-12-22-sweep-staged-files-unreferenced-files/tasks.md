## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" on the current main, and record each difference in the pull request body. Check: the pull request body lists the differences.

## 1. The holds of a publish and of a delete

- [x] 1.1 Write the hostile test of the keys that a delete accepts. Check: TestParseSweepKey in `pkg/registry` passes
- [x] 1.2 Write the conformance suite of the holds before the SQL adapters: a publish with no live hold, a delete of a named blob, of a blob of a damaged row and of a held blob, the race of a publish and a delete, a claim that is not live, a foreign namespace, a bad argument and maintenance mode. Check: `registrytest.RunBlobHolds` passes on the memory reference, on SQLite and on PostgreSQL
- [x] 1.3 Add the table `registry_blob_holds` to each baseline and to the emptied tables of a backup. Check: a restore ends each hold (`RunStoredBlobBackup`)
- [x] 1.4 Hold the content blobs in the provider, the module and the plugin publish, wait for a delete, and answer 503 `registry.publish-busy`. Check: TestPublishDuringDeleteKeepsStagedFiles, TestPublishWaitsForDelete, TestPublishHoldsBlobsWhileItStores, TestPublishWithEndedHoldStoresNothing and TestFailedPublishEndsItsHold pass
- [x] 1.5 Regenerate the API description and the golden files of the clients, and write the 503 into `docs/reference/registry-api.md` and `docs/registry/pulumi-plugins.md`. Check: TestAPIDescriptionGolden passes

## 2. The sweep

- [x] 2.1 Write the tests of the sweep first: the age of a staged file and of a content blob, a shared blob, a restored blob, a fresh unknown key, a failed delete, a failed end of a hold, a listing error, a takeover, a foreign cursor, a revoked grant, a backup that runs, and a store that lists more than 10000 keys. Check: each test fails without the sweep
- [x] 2.2 Add the housekeeping principal, its role and the action `server:sweep-registry`. Check: the tests of the housekeeping roles pass
- [x] 2.3 Add the cursor table and its port, with conformance tests. Check: a write with a lost claim is refused on both adapters
- [x] 2.4 Build the sweep, its schedule in the worker component and its metrics, and remove the deletion at the start of an upload. Check: a wiring test and a metrics test pass
- [x] 2.5 Show the age in the registry limits document. Check: the limits test passes

## 3. Definition of done

- [x] 3.1 Run an e2e step with the real server: an upload, a refused publish, then the sweep. Check: `E2E_SERVER=binary` TestRegistrySweep passes
- [x] 3.2 Write the sweep into `docs/reference/write-attempts.md`, `docs/reference/registry-api.md` and `docs/guides/principals-and-groups.md`, and do the usability check from the pages alone. Check: `make docs-lint` passes
