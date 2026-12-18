Issue: #5294.

## Why

**Persona: developer.** A developer runs OpenTofu against a server with the
fs blob store. Two servers on one blob directory, or two services in one
process, upload the same state version at the same time. One upload must win
and the other must fail with `ErrUploadDenied`. Today the losing upload can
fail with a raw file system error:

```
upload state sv-...: store content: put <key>: open directory:
openat namespaces/ns-.../tofu/ws-.../sv-...: no such file or directory
```

The developer cannot do anything with this error. It is not a defined
outcome of a Put.

## Problem

Short form: problem, evidence, fix boundary, check.

- Upload A records its attempt key, then puts its blob. Upload B records its
  own attempt key, and the store returns the key of A as superseded. B
  deletes the blob of A (`noteAttempt` in `pkg/workspace/service.go`).
- When the Delete of B lands after the link of A and before A syncs the
  directory, the Delete removes the last object of the directory and prunes
  the directory. A then opens the directory by its name to sync it, and the
  open fails with ENOENT (`syncDir` in `pkg/blob/fs/fs.go` on main).
- The same window is open between the MkdirAll and the link: a prune can
  remove the directory there. The link step tries again, but each try widens
  the window that a busy Delete in the same directory can hit.

## Evidence

- The test `TestPutWhenDeleteOfItsKeyPrunesTheDirectory` with a hook after
  the link fails on main with the error of the issue:
  `put namespaces/ns/tofu/ws/sv/attempt-1: open directory: openat
  namespaces/ns/tofu/ws/sv: no such file or directory`.
- A directory leaves its name only by an rmdir, and an rmdir removes only an
  empty directory. So when the directory of a linked key is gone, the key was
  deleted after the link.

## What Changes

- `Put` opens the directory of the key before the link and syncs the
  directory through that handle after the link. The handle stays valid when
  a Delete removes the directory, so the sync never opens the directory by its
  name after the link.
- When the directory at the name is no longer the directory of the handle,
  `Put` syncs the directory at the name too. A missing directory at that step
  is not an error: the key was deleted after the link.
- Each Put of a Store holds a read lock from the MkdirAll to the link. The
  prune of a Delete of the same Store takes the write lock, so it cannot
  remove the directory in that window. Puts do not wait for each other. The
  tries of the link stay for a prune by another Store or another process on
  the same directory.
- The open of the directory tries again when the directory is missing, and
  refuses a name that is not a directory.

## Fix boundary

`pkg/blob/fs` only. No port, no API, no schema and no docs page changes. The
workspace service keeps its delete of a superseded attempt.

## Check

- New tests in `pkg/blob/fs` reproduce each window with a hook in the Put, in
  a known order, with no sleep.
- `go test -race -count=300` of the new tests and of
  `TestConcurrentUploadAcrossServicesKeepsCurrent` in `pkg/workspace`.

## ADR check

**ADR 250, decision 1 (owner, the project owner decided the ADR):** "Every
security-relevant path has at least two independent layers. Each layer must
stop the attack alone, without help from the others."
- Effect: the paths still go through `os.Root`. The open of the directory
  refuses a name that is not a directory, and the link refuses it too. Each
  check has its own test. Conflict: none. Changed by: ADR 382 and ADR 396
  extend it; neither changes these lines.

**ADR 364, decision 1 (owner):** "Fields are unexported, so that only a
constructor can make a value."
- Effect: the test hooks are unexported fields of the Store. Only a file
  that ends in `_internal_test.go` sets them, so the product has no setter.
  Conflict: none. Changed by: none.

## Open questions

None.

Questions considered and answered:

- Does a Put that reports success after its key was deleted break the
  contract of `blob.Store`? No. The Put linked the object before the Delete,
  so the order is Put, then Delete. A Get after both returns `ErrNotFound`,
  as after any Put and Delete in that order.
- Does the lock make a Delete wait for an upload of a large body? No. A Put
  takes the lock after it wrote the temporary file, and holds it only for the
  MkdirAll, the open and the link.
- Does the lock cover two servers on one directory? No. The tries of the link
  and the sync of the directory at the name stay for that case.
