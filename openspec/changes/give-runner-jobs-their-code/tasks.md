## Pull requests

The parts land in this order, each in its own pull request: the spec, 1, 2, 3, 4, 5, 6. Part 6 waits for #1211.

## 1. The pack reader (`pkg/launcher/internal/gitpack`)

- [x] 1.1 Add the package with `Read`, `Pack.Size` and `Pack.Open`, as the Contract of `design.md` gives them, and `pkg/launcher/internal/gitpack/leak_test.go`. Check: `TestReadFromGit` reads packs that `git pack-objects` makes, in SHA-1 and SHA-256, with offset deltas and with reference deltas, and every object equals the answer of `git cat-file`.
- [x] 1.2 SECURITY. The header, the count, the entry reader and the trailer. Test: `TestHostilePack`, one row for each refusal. Removal tests: remove a check, and its row fails. Denial entry: none, as `design.md` says under "Layers".
- [x] 1.3 SECURITY. The delta reader. Test: `TestHostileDelta`. Removal tests as 1.2. Denial entry: none, as 1.2.
- [x] 1.4 SECURITY. The limits. Tests: `TestInflatedLimit`, `TestObjectLimit` and `TestDeltaLimit`, each at the limit and one above it. `TestDeltaMemory` proves that a base is one time in memory. Removal tests as 1.2. Denial entry: none, as 1.2.
- [x] 1.5 SECURITY. The fuzz target `FuzzRead`: no input makes a panic, and each object of an accepted pack has the ID of its content.
- [x] 1.6 SECURITY. The second read. Tests: `TestChangeAfterRead`, `TestExactRead` and `TestOpenDiskError`: a pack or a spool that changed gives `ErrCorrupt`, also to a caller that reads exactly the size, and a disk error stays a disk error. Removal tests as 1.2. Denial entry: none, as 1.2.
- [x] 1.7 The depguard rule `launcher` covers `pkg/launcher/internal/gitpack`. Check: an import of `internal/` in the package fails the lint.
- [x] 1.8 `TestDeltaOfDelta` has a reference delta before its base in the pack, and `TestDeltaMakesItsOwnBase` a delta whose result is an object that the pack has already: the reader ends, and each object has the ID of its content.

## 2. The checkout (`pkg/launcher/internal/checkout`)

- [x] 2.1 Add the package with `Write` and `DefaultLimits`, and `pkg/launcher/internal/checkout/leak_test.go`. Check: `TestWriteFromGit` writes a commit of a real repository with nested directories, an executable file, a symbolic link, an empty file and a gitlink, in SHA-1 and SHA-256, and the result equals the checkout of git with no `.git`.
- [x] 2.2 SECURITY. The hash and the size of the pack. Test: `TestHostilePackHash`. Removal test: remove the compare, and the test fails. Denial entry: none, as 1.2.
- [x] 2.3 SECURITY. The commit and the objects that it reaches. Test: `TestMissingObject`: the commit, a tree or a blob is not in the pack, or the ID names an object of another type; no file is written. Removal test: remove the check of the type, and its row fails. Denial entry: none, as 1.2.
- [x] 2.4 SECURITY. The tree reader. Test: `TestHostileTree`: the names ``, `.`, `..`, `.git`, `.GIT`, `.git` with a character that a file system can ignore, `git~1`, a name with `/`, a double name, `.git.`, `.git::$INDEX_ALLOCATION`, `x\.git\config`, and an unknown mode; no file is written. Removal test: remove each rule, and its row fails. Denial entry: none, as 1.2.
- [x] 2.5 SECURITY. The walk limits. Test: `TestWalkLimits`, `TestLengthLimits`, `TestFileBytesLimit` and `TestPlanMemory`: a tree that names itself many times through few objects, the entry limit, the byte limit, the tree size, the name length, the path length and the depth, each at the limit and one above it. Removal test: remove a limit, and its row fails. Denial entry: none, as 1.2.
- [x] 2.6 SECURITY. The link rule. Test: `TestHostileLink`: an absolute target, a target above the directory, `..` after a name, a chain of links that leaves the directory only together, an empty target, a target above its length limit and a target with a NUL byte. Removal test: remove each rule, and its row fails. Denial entry: none, as 1.2.
- [x] 2.7 SECURITY. The write layer. Test: `TestWriteLayer` gives a plan with a hostile path or with two equal names straight to the writer, as if the checks before it failed: nothing is written outside the directory, and no file is replaced. A directory that is not empty is refused. `TestModes` runs with the umask 0077 and finds the modes of the commit. Removal test: replace `O_EXCL` and `Mkdir` with calls that accept an existing entry, and the test fails. Denial entry: none, as 1.2.
- [x] 2.8 Remove the interface `source.Checkout` from `internal/source`. Check: `rg -n "type Checkout" internal/source` gives no line.

## 3. The snapshot store

- [x] 3.1 Conformance first: `internal/source/sourcetest` with a case for each method and each error of the Contract.
- [x] 3.2 The tables in the baseline of both dialects, the queries and the adapters. Check: the suite passes on SQLite and PostgreSQL. The backup leaves both tables out, and the comment of `backup.EmptiedTables` says why.
- [x] 3.3 SECURITY. The fence and the namespace of each write. Test: the cases of `testFence` and `testForeignNamespace` of the suite. Removal test: remove the fence check, and the case fails. Denial entry: none; a stale fence is a retry of the worker and not a refusal of a caller.
- [x] 3.4 SECURITY. A stored row is not trusted. Test: `TestDecodeHostile`, one row for each field that is not valid, with a request that does not match its key. Removal test: remove a check, and its row fails. Denial entry: none; the store fails with an error of the server.
- [x] 3.5 The sweep never takes the snapshot of a job that starts or is open. Test: the cases of the suite for each state of a job and for a job with a link and no row. On PostgreSQL, `TestSourceSnapshotRowLock` proves that `Begin` and `Retire` wait for each other.
- [x] 3.6 A fetch that ends with no result does not block its commit. Test: the case `testLostFetch` of the suite, for each end state of a durable operation. Removal test: remove the read of the operation, and the case fails.

## 4. The operation `source.fetch`

- [x] 4.1 The handler, wired in the server with `gitfetch.New` and the address rules, the TLS policy and the root certificates of the Git host connections. Check: `TestFetchOperation` gets a commit from a fake Git host, and the opened blob has the recorded hash.
- [x] 4.2 A failure that cannot pass sets the reason. An error that can pass runs again. Test: `TestFetchFailure`, one row for each error of the port. The last attempt of an error that can pass ends with its class as the reason. A filter that needs submodules or large files fails with its reason.
- [x] 4.3 SECURITY. The pack is sealed and bound to the snapshot ID. Test: `TestSourceBlobSwap`: the blob of another snapshot and a changed blob do not open. Removal test: remove the binding, and the test fails. Denial entry: none; the reader fails with an error of the server.
- [x] 4.4 A failed fetch does not block its commit (ADR 441). Test: `TestFetchAgainAfterFailure`: a fetch fails because the Git host does not have the commit, the test pushes the commit, and the next job has a new operation that ends `ready`. `TestFetchLost`: the operation ends through a final failure, the limit of the stopped holders and the limit of the releases, each with no call of `Fail`, and the next job gets a new fetch.
- [x] 4.5 The sweep of old snapshots, with an audit entry for each delete. Check: `TestSnapshotSweep` deletes the row and each blob after 7 days, and `TestSnapshotSweepYoung` keeps them until then. The conformance suite of the store keeps a snapshot with an open job. `TestSourceSweepOperation` runs the sweep with the worker of a server and the stored grant. `TestSweepCrash` stops after each of the three steps, and the next sweep ends the work. `TestSweepPages` deletes the snapshots after a full page that it cannot delete. `TestSweepPartsOfAList` reaches each directory of a namespace with runs that read two blobs each. `TestSweepOrphans` deletes the blob of a late worker and the blobs after a restore, and keeps the prefix of a snapshot with a row. `TestSweepWithoutGrant` deletes nothing and writes the denied entry. `TestSweepWaitsForBackup`: a sweep deletes no blob while a backup or a restore runs.

## 5. The session route and the download

- [x] 5.1 The route and `Assignment.Source`, with the page `docs/reference/runner-api.md`. Check: a route test for each row of the Contract.
- [x] 5.2 SECURITY. The snapshot comes only from the claim. Test: `TestSourceOfAnotherJob`. Removal test: read the ID from the request, and the test fails. Denial entry test: a session with a lost claim writes the entry that the other session paths write.
- [x] 5.3 The download in `pkg/launcher/run/source.go`: the wait of at most 10 minutes, the hash, the checkout as the step user, and the exit code 68 with the reason. Check: `TestSourcePhase`, with and without a step user.
- [x] 5.4 SECURITY. The operation `checkout` of the step child, as the Contract gives it. Tests: `TestCheckoutChildAnswer`, `TestCheckoutChildStop`, `TestCheckoutChildStuck` and `TestCheckoutInput`, with a real second user. The launcher signals only through another child: a cancel and the time limit stop the child, a child with no result, with two results or with too much output fails the phase, and the child cannot write a file of the launcher. Removal test: remove a compare, and its row fails. Denial entry: none, as 1.2.
- [x] 5.5 The claim stays renewed during the download and the checkout. Test: `TestSourceRenewal`: a download that is longer than the claim keeps it, and a lost claim, a cancel, a stop and the time limit end it (`TestSourceStops`).
- [x] 5.6 SECURITY. The limits of the download. Test: `TestHostileDownload`: more bytes than the size, fewer bytes, another hash, another commit, a size above the limit. Removal test: remove a compare, and its row fails. Denial entry: none, as 1.2.
- [ ] 5.7 A job that names a commit and has no snapshot starts no step. Test: `TestSourceAfterRestore`: a restore with a job that waits for a runner, and the phase ends with the reason.
- [x] 5.8 SECURITY. The commit does not choose the plan of a phase. Tests: `TestCodeAtTheOutputPath`, with and without a step user, `TestPlanPaths`, and the rows for an output in `TestCheckoutInput`. Removal test: follow the links in `outputFree`, and the rows with a link fail. Denial entry: none, as 1.2.

## 6. The job start and the proof

- [x] 6.1 The start resolves the ref, stores the commit on the job, links the job to the snapshot, and starts `source.fetch` in its transaction. Check: `TestStartResolvesCommit`; a start that rolls back leaves no snapshot and no operation. `TestStartUnknownRef`: a ref that does not exist gives 422 `job.ref-not-found`, and no job exists.
  - [x] 6.1.1 SECURITY. The commit and its source on the job, the link to the snapshot and the fetch in the transaction of the start, on both databases, and the answers 422 and 503. Tests: `TestStartResolvesCommit`, `TestStartUnknownRef`, `TestStartKeepsPlannedCommit`, `TestStartRefusesUnknownNamedCommit`, `TestJobStartWithSourceConformance`. Removal tests: remove a guard of the start, and its test fails. Denial entry: each refusal.
  - [x] 6.1.2 The server gives the job service the source filters when it runs `source.fetch`. Checks: `TestJobStartFetchesSource`: two starts through the API have one snapshot that ends `ready`. `TestJobStartRefusals`: each refusal makes no job and writes one denied entry.
  - [x] 6.1.3 SECURITY. The limit of the starts that ask the Git host and make no job, and the exact lookup of a branch or a tag. Tests: `TestStartLimitOfOneCaller`, `TestStartLimitOfOneNamespace`, `TestStartLimitCountsNoJob`, `TestStartLimitCountsRetriesAtTheSameTime`, `TestJobStartLimit`, `TestJobStartLimitOfTheServer`, `TestStartRefProtectedWithoutConnection`, `TestExactRefRefusesAnswer`. Removal tests: remove a guard, and its test fails. Denial entry: one when the limit starts, and a count of the others.
- [x] 6.2 The e2e step: a runner runs a real `tofu plan` on a commit of the fake Git host, on both databases. Check: `TestJobSourceOpenTofu`: a push after the start changes nothing, a drift check uses the same start, a job whose code never comes runs no step, and a start whose job could get no code is refused.
- [ ] 6.3 The guides `docs/guides/jobs.md` and the runner guide, and the usability check of the user path.
- [ ] 6.4 Confirm `make check`. Check: zero findings. Confirmed by: CI.
