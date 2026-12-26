# Tasks

No task starts on main before the owner accepts option A of ADR 476.

Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 1. The format

- [ ] 1.1 SECURITY. `Producer` with unexported fields, `UploadProducer`, `ErrProducer`, the list of producers and the field `salt`, in `internal/source/fileset/fileset.go` and `internal/source/fileset/convert.go`. Check: NEW `TestUploadDigestHidesTheContent` with the rows of the design. It fails on main. NEW `TestUploadNeedsAToken` for an empty token and a zero producer. Removal: a salt that does not depend on the token fails the first test, and a removed check fails the second. Denial entry: none, the package has no caller of its own. The upload route writes the entry.
- [ ] 1.2 SECURITY. `Read` refuses the manifests of the design. Check: NEW `TestSaltFollowsTheProducer` with one row for each manifest, each with its own correct digest. Removal: each row fails without its check. Denial entry: none, a damaged set is an error of the server or of the launcher, and the step fails.
- [ ] 1.3 SECURITY. The text forms of `Set` and `Producer`. Check: NEW `TestTextShowsNoManifest` prints both with `%v`, `%+v`, `%#v`, `%s`, `%d`, `%x` and `%q` and with `slog` as text and as JSON, and searches for the salt as text, as hexadecimal and as decimal bytes. Removal: it fails without the methods. Denial entry: none, nothing is refused.
- [ ] 1.4 The tests that build a producer as a literal: `TestGolden` and `TestSameBytes` in `internal/source/fileset/fileset_test.go` use the producer `test` of the test list and keep their golden files. The suite `internal/filesets/filesetstest` (NEW, from #6298) uses `UploadProducer`. The package comment of `internal/source/fileset/fileset.go` says when equal files give equal bytes. Check: the tests pass, and no golden file changes.

## 2. The upload

- [ ] 2.1 SECURITY. A repeat and a race end with one file set. Check: NEW `TestRepeatedUploadKeepsItsFileSet` on SQLite and PostgreSQL. It stops the first upload after the record of the file set and before the end of the upload, and sends the same bytes again. NEW `TestTwoUploadsOneFileSet` sends the same bytes two times at the same time. Each ends with one record, one item key and one version that names it. Removal: a random salt fails both. Denial entry: the same test sends other bytes to the ended version. It gets 403, no second record and one denied audit entry.
- [ ] 2.2 SECURITY. A request with no live token makes no file set. Check: NEW `TestUploadWithNoLiveToken` for a missing, wrong and expired token: 403, no record, no blob and one denied audit entry each. Removal: it fails without the check of the capability before the conversion.
- [ ] 2.3 The plan names the file set of its configuration version. Check: the e2e step of the plan reads the digest of the job and of the version, and they are equal. The change `opentofu-remote-apply` gets the same task for the apply in the pull request that does this one.

## 3. Texts

- [ ] 3.1 The design of `cli-driven-remote-execution` and the comments in `internal/remoterun` and in the record of the file set say that the digest confirms no guess, and name the limit that stays. Today they say that it can confirm one. The docs page of remote plans still says that a person must change a leaked secret after a redaction. Check: `git grep -n -i guess -- openspec internal docs` has no text that says that the digest of an upload confirms a guess, but for ADR 476, RFC 74 and this change.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings. An independent security review passes.
