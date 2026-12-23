# Give a runner job its code: snapshot store, fetch, session route and checkout

Issue: #5569. Also part of #970, #1079, #1374, #2222 and #2922.

## Why

A **developer** starts a plan job of a workspace with a code location. Today the job cannot work: the steps run in an empty directory. ADR 135 has the design, and the parts that connect it do not exist:

- `rg -n gitfetch --glob '*.go' pkg cmd internal | grep -v '^internal/gitfetch/'` gives no line: nothing calls the fetcher.
- `rg -n KindFetch --glob '*.go'` gives only `internal/source/source.go`: no worker runs `source.fetch`.
- `internal/api/runnerapi/session.go` sets `Source: nil` in each assignment, and no route serves `/runner/v1/session/source`.
- `pkg/launcher/run/run.go` refuses an assignment with a source: "this launcher release cannot download a source snapshot".

A **runner operator** needs the check of the code on the runner. The content of a repository comes from many people: a pack must not write outside its directory, fill the disk or use all the memory of the host.

The user path after this change:

1. The developer starts a job with `POST /api/dustpan/v1/namespaces/{namespace}/jobs`. A ref that does not exist is refused at the start, with the ref and the repository in the error.
2. The server gets the pack while the job waits for a runner. The job names its commit.
3. The launcher downloads the pack, checks it, writes the files and runs the steps in the directory of the code location.
4. When the fetch fails, the phase fails with the reason, for example "the Git host does not have the commit". The developer reads it with `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}`, pushes the commit and starts the job again.

## What Changes

1. **The snapshot store.** `source.Store` for SQLite and PostgreSQL, with a conformance suite. One namespace has one live snapshot for each snapshot key.
2. **The operation `source.fetch`.** Its handler gets the pack through `internal/gitfetch`, seals it with the data key of the namespace and writes it to the blob store. It records the hash and the size, or the reason of the failure.
3. **The session route `GET /runner/v1/session/source`** and `Assignment.Source`. It answers `source-not-ready` with `Retry-After` while the fetch runs, and `source-failed` with the reason after a failure.
4. **A reader of a git pack (`pkg/source/gitpack`, new).** It reads a pack of version 2 or 3 with the standard library, resolves each delta, and computes the ID of every object from its content. It holds at most one object in memory, and writes the result of a delta to a spool file. The server can use the same reader later for submodules.
5. **The checkout (`pkg/launcher/checkout`, new)** and the download in the launcher. The checkout checks the SHA-256 of the pack, every object, path, mode and link that the commit reaches, and the limits. Only then it writes the files, as the step user when there is one.
6. **The job start.** The server resolves the ref to a full commit ID before the start transaction. The transaction stores the commit on the job, links the job to the snapshot and starts `source.fetch`.
7. **The retention.** A sweep deletes a snapshot 7 days after the end of the last job that names it.

### Not in this change

- The content of submodules and Git LFS objects (ADR 135 decision 6). A commit of a namespace whose filter allows submodules or large files, or has `failOnDenied`, fails its fetch with the reason "this server release cannot get submodules or Git LFS objects". It never runs with a part of its code missing in silence. With the default filter, a gitlink is an empty directory and a pointer file stays as it is, as decision 6 says.
- The trusted-source checks of #2922, the credentials of a profile, and a job of a Pulumi stack (#5570).

## Depends on

The job start (part 6) changes files that wait for #1211. The other parts do not. Until part 6 lands, the tests make the snapshot of a job through the store.

## Usability

No CLI command starts or shows a job today, so the path uses the API. The job shows its commit. Each failure of the fetch or of the check ends the phase with a reason that names what failed and the path or the object. The check of the user path is task 6.3.

## ADR check

Quotes are from `docs/adr/` on main at 6726d8f. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 135: The source pipeline: snapshots of git packs.** Changed by: ADR 199 (extends decision 1), ADR 213 (extends decision 6), ADR 220 (changes decision 9), ADR 222 and ADR 226 (decision 6). Current rule: "this ADR, with ADR 199, 213, 220, 222, 226". ADR 441 of this change changes decision 2. None of them changes decisions 4, 5 or 8.

- Decision 4 (owner): "Before it writes a file, the launcher checks" the SHA-256 of the pack, "the hash of each object is its ID, in the object format of the repository, SHA-1 or SHA-256, after the resolution of each delta", that "every tree and blob that the commit reaches is in the pack", that "no path has a part `..`, a part `.git` in any case, or a NUL byte, and no path leaves the work directory" and that "a symbolic link points inside the work directory". Requirements 1 to 4 of the delta spec are these checks. No conflict.
- Decision 4 (owner): "The launcher reads the pack format with its own code, from the standard library, with no go-git." No module is added. No conflict.
- Decision 5: "with their modes: regular, executable and symbolic link. It writes no `.git` directory." No conflict.
- Decision 8: "A pack has at most 2 GiB, a checkout at most 8 GiB and 500,000 files" and "A limit fails [...] the checkout with `source.ErrTooLarge`." The limits have the same values. This change counts links and directories in the 500,000 too. `design.md` adds limits for what ADR 135 does not name, for example the length of a path and the number of the objects. The launcher cannot import `internal/source` (the depguard rule `launcher`), so the new packages have their own error values with the same meaning. No conflict.

- Decision 2 (owner): "the job store starts one durable operation of the kind `source.fetch`, with the snapshot key as its start key, in the transaction of the start." This change starts it in that transaction, but with the start key `source.fetch/<snapshot ID>`. ADR 441 changes this point and gives the reason. Decision 2 has the mark (owner), and the owner accepted ADR 441 on 22 December 2026. No conflict.
- Decision 3: "A snapshot that is not ready answers `source-not-ready` with `Retry-After`. The launcher waits up to 10 minutes. A snapshot that failed fails the phase with the reason of the `source.fetch` operation". The route and the launcher do this. No conflict.
- Decision 9, changed by ADR 220: the blob key is `namespaces/<namespace ID>/source/<snapshot ID>/...`, and the server deletes the blobs "7 days after the end of the last job that names the snapshot". A backup does not hold the blobs, so it does not hold the rows. No conflict.
- Decision 10: "with the data key of the namespace". The handler seals the pack as a stream. No conflict.

**ADR 131: The runner protocol.** Changed by: ADR 139 (extends decision 6). It names `GET /session/source`. This change adds the error code `source-failed`. ADR 323 lets a new code land before 1.0. No conflict.

**ADR 134: The launcher.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 and ADR 416. The launcher ends with the exit code 68 when the check of the source fails. No conflict.

**ADR 362 (owner): stable IDs.** The unique index of the live snapshots uses the namespace ID, and the blob keys use it too. The input of the operation has the namespace ID. The request names the connection by its ID. No conflict.

**ADR 139: Runner dependencies and the runner module.** Changed by: ADR 282 (decision 4). It keeps the launcher on the standard library. No dependency is added. No conflict.

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5). The design lists each layer and its hostile test. Decision 6 says "No custom cryptography, parsers or escaping". The pack format needs a parser of our own, and ADR 135 decision 4 (owner) asks for exactly that. The hashes and the decompression are the standard library. No open conflict.

**ADR 278: Linux and macOS only.** The checkout must be safe on a file system that does not tell `A` from `a`. The design has a rule for it. No conflict.

## Open questions

none

Questions that were considered and have an answer:

- Which start key does `source.fetch` have? `source.fetch/<snapshot ID>`, decided by the project owner in ADR 441. With the snapshot key, a failed fetch would block its commit forever.
- Where does a delta result go, in memory or on disk? On disk, in a spool file that the caller gives. A chain of deltas of large objects in memory has no useful bound.
- Which symbolic link is "inside the work directory" when a target passes through another link? The rule accepts `..` only at the start of a target. Then the check needs no simulation of other links (see `design.md`). A target such as `a/../b` is refused, with a reason that names the rule. ADR 135 asks for a link that points inside; this rule is stricter for a target form that is rare.
- What does a loop of links do? Nothing: it points nowhere, inside the directory. The checkout writes it.
- Does an extra object in the pack fail the check? No. The checkout never writes an object that the commit does not reach.
- Is SHA-1 enough? ADR 135 decision 4 names it for a repository in that format. The launcher also checks the SHA-256 of the pack that the server recorded. A person who can make a SHA-1 collision and push both files is not stopped by this check. Git has the same limit on a repository in the SHA-1 format, less its detection of known attacks, which the standard library does not have.
- The adversarial second pass of `openspec/project.md` asks for a model of another provider. This session has no such model, so the pass is not done. The pull request body says so.
