## Pull requests

The parts land in this order, each in its own pull request: the spec, 1, 2, 3, 4, 5, 6. Part 6 waits for #1211.

## 1. The pack reader (`pkg/source/gitpack`)

- [x] 1.1 Add the package with `Read`, `Pack.Size` and `Pack.Open`, as the Contract of `design.md` gives them, and `pkg/source/gitpack/leak_test.go`. Check: `TestReadFromGit` reads packs that `git pack-objects` makes, in SHA-1 and SHA-256, with offset deltas and with reference deltas, and every object equals the answer of `git cat-file`.
- [x] 1.2 SECURITY. The header, the count, the entry reader and the trailer. Test: `TestHostilePack`, one row for each refusal. Removal tests: remove a check, and its row fails. Denial entry: none, as `design.md` says under "Layers".
- [x] 1.3 SECURITY. The delta reader. Test: `TestHostileDelta`. Removal tests as 1.2. Denial entry: none, as 1.2.
- [x] 1.4 SECURITY. The limits. Tests: `TestInflatedLimit`, `TestObjectLimit` and `TestDeltaLimit`, each at the limit and one above it. Denial entry: none, as 1.2.
- [x] 1.5 SECURITY. The fuzz target `FuzzRead`: no input makes a panic, and each object of an accepted pack has the ID of its content.

## 2. The checkout (`pkg/launcher/checkout`)

- [ ] 2.1 Add the package with `Write` and `DefaultLimits`, and `pkg/launcher/checkout/leak_test.go`. Check: `TestWriteFromGit` writes a commit of a real repository with nested directories, an executable file, a symbolic link, an empty file and a gitlink, in SHA-1 and SHA-256, and the result equals the checkout of git with no `.git`.
- [ ] 2.2 SECURITY. The hash and the size of the pack. Test: `TestHostilePackHash`. Removal test: remove the compare, and the test fails. Denial entry: none, as 1.2.
- [ ] 2.3 SECURITY. The commit and the objects that it reaches. Test: `TestMissingObject`: the commit, a tree or a blob is not in the pack, or the ID names an object of another type; no file is written. Denial entry: none, as 1.2.
- [ ] 2.4 SECURITY. The tree reader. Test: `TestHostileTree`: the names ``, `.`, `..`, `.git`, `.GIT`, `.git` with a character that a file system can ignore, `git~1`, a name with `/`, a double name and an unknown mode; no file is written. Denial entry: none, as 1.2.
- [ ] 2.5 SECURITY. The walk limits. Test: `TestWalkLimits`: a tree that names itself many times through few objects, the entry limit, the byte limit and the path length, each at the limit and one above it. Denial entry: none, as 1.2.
- [ ] 2.6 SECURITY. The link rule. Test: `TestHostileLink`: an absolute target, a target above the directory, `..` after a name, a chain of links that leaves the directory only together, an empty target and a target with a NUL byte. Denial entry: none, as 1.2.
- [ ] 2.7 SECURITY. The write layer. Test: `TestWriteLayer` gives a plan with a hostile path or with two equal names straight to the writer, as if the checks before it failed: nothing is written outside the directory, and no file is replaced. A directory that is not empty is refused. Denial entry: none, as 1.2.

## 3. The snapshot store

- [ ] 3.1 Conformance first: `internal/source/sourcetest` with a case for each method and each error of the Contract.
- [ ] 3.2 The tables in the baseline of both dialects, the queries and the adapters. Check: the suite passes on SQLite and PostgreSQL. The backup leaves both tables out, and the comment of `backup.EmptiedTables` says why.
- [ ] 3.3 SECURITY. The fence and the namespace of each write. Test: the cases of `testFence` and `testForeignNamespace` of the suite. Removal test: remove the fence check, and the case fails. Denial entry: none; a stale fence is a retry of the worker and not a refusal of a caller.
- [ ] 3.4 SECURITY. A stored row is not trusted. Test: `TestDecodeHostile`, one row for each field that is not valid, with a request that does not match its key. Removal test: remove a check, and its row fails. Denial entry: none; the store fails with an error of the server.
- [ ] 3.5 The sweep never takes the snapshot of a job that starts or is open. Test: the cases of the suite for each state of a job and for a job with a link and no row. On PostgreSQL, `TestSourceSnapshotRowLock` proves that `Begin` and `Delete` wait for each other.

## 4. The operation `source.fetch`

- [ ] 4.1 The handler, wired in the server with `gitfetch.New` and the address rules, the TLS policy and the root certificates of the Git host connections. Check: `TestFetchOperation` gets a commit from a fake Git host, and the opened blob has the recorded hash.
- [ ] 4.2 A failure that cannot pass sets the reason. An error that can pass runs again. Test: `TestFetchFailure`, one row for each error of the port. A filter that needs submodules or large files fails with its reason.
- [ ] 4.3 SECURITY. The pack is sealed and bound to the snapshot ID. Test: `TestSourceBlobSwap`: the blob of another snapshot and a changed blob do not open. Removal test: remove the binding, and the test fails. Denial entry: none; the reader fails with an error of the server.
- [ ] 4.4 A failed fetch does not block its commit (ADR 441). Test: `TestFetchAgainAfterFailure`: a fetch fails because the Git host does not have the commit, the test pushes the commit, and the next job has a new operation that ends `ready`.
- [ ] 4.5 The sweep of old snapshots, with an audit entry for each delete. Check: `TestSnapshotSweep` keeps a snapshot with an open job, and deletes the row and each blob after 7 days.

## 5. The session route and the download

- [ ] 5.1 The route and `Assignment.Source`, with the page `docs/reference/runner-api.md`. Check: a route test for each row of the Contract.
- [ ] 5.2 SECURITY. The snapshot comes only from the claim. Test: `TestSourceOfAnotherJob`. Removal test: read the ID from the request, and the test fails. Denial entry test: a session with a lost claim writes the entry that the other session paths write.
- [ ] 5.3 The download in `pkg/launcher/run/source.go`: the wait of at most 10 minutes, the hash, the checkout as the step user, and the exit code 68 with the reason. Check: `TestSourcePhase`, with and without a step user.
- [ ] 5.4 SECURITY. The limits of the download. Test: `TestHostileDownload`: more bytes than the size, fewer bytes, another hash, another commit, a size above the limit. Removal test: remove a compare, and its row fails. Denial entry: none, as 1.2.

## 6. The job start and the proof

- [ ] 6.1 The start resolves the ref, stores the commit and the snapshot on the job, and starts `source.fetch` in its transaction. Check: `TestStartResolvesCommit`; a start that rolls back leaves no snapshot and no operation.
- [ ] 6.2 The e2e step: a runner runs a real `tofu plan` on a commit of the fake Git host, on both databases.
- [ ] 6.3 The guides `docs/guides/jobs.md` and the runner guide, and the usability check of the user path.
- [ ] 6.4 Confirm `make check`. Check: zero findings. Confirmed by: CI.
