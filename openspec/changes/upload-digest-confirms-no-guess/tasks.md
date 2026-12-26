# Tasks

No task starts on main before the owner accepts option A of RFC 152. The first pull request with code also adds the ADR.

Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 1. The format

- [ ] 1.1 SECURITY. `Producer` with unexported fields, `UploadProducer`, `ErrProducer`, the list of producers and the field `salt`, in `internal/source/fileset/fileset.go` and `internal/source/fileset/convert.go`. Check: NEW `TestUploadDigestHidesTheContent` with the rows of the design. It fails on main. NEW `TestUploadNeedsAToken` for a zero token, a version of 3 bytes and a zero producer. NEW `TestTokenFitsTheKey` fails for a token of more than 64 bytes. `TestConvertProducer` in `internal/source/fileset/hostile_test.go` expects `ErrProducer`. Removal: a salt that does not depend on the token fails the first test, and a removed check fails the second. Denial entry: none, the package has no caller of its own. The upload route writes the entry.
- [ ] 1.2 SECURITY. `Read` refuses the manifests of the design. Check: NEW `TestSaltFollowsTheProducer` with one row for each manifest, each with its own correct digest. Removal: each row fails without its check. Denial entry: none, a damaged set is an error of the server or of the launcher, and the step fails.
- [ ] 1.3 SECURITY. The text forms of `Set` and `Producer`. Check: NEW `TestTextShowsNoManifest` prints `Set`, `*Set`, `Producer` and a struct with each in an unexported field, with `%v`, `%+v`, `%#v`, `%s`, `%d`, `%x`, `%q` and `%t` and with `slog` as text and as JSON, and searches for the salt, a path, the hash of a file and the hash of the tar file, each as text, as hexadecimal and as decimal bytes. Removal: it fails without the methods, and it fails with a pointer in place of the function. Denial entry: none, nothing is refused.
- [ ] 1.4 The tests that build a producer as a literal: `TestGolden` and `TestSameBytes` in `internal/source/fileset/fileset_test.go` use the producer `test` of the test list and keep their golden files. The suite `internal/filesets/filesetstest` (NEW, from #6298) uses `UploadProducer`. The package comment of `internal/source/fileset/fileset.go` says when equal files give equal bytes. Check: the tests pass, and no golden file changes.

## 2. The upload

- [ ] 2.1 SECURITY. A repeat and a race end with one file set. Check: NEW `TestRepeatedUploadKeepsItsFileSet` on SQLite and PostgreSQL. It stops the first upload after the record of the file set and before the end of the upload, and sends the same bytes again. NEW `TestTwoUploadsOneFileSet` sends the same bytes two times at the same time. Each ends with one record, one item key and one version that names it. Removal: a random salt fails both. Denial entry: the same test sends other bytes to the ended version. It gets 403, no second record and one denied audit entry. Removal: without `CheckBody`, it finds a second record.
- [ ] 2.2 SECURITY. A request with no live token makes no file set. Check: NEW `TestUploadWithNoLiveToken` for a missing, wrong and expired token: 403, no byte read from the body, no spool file, no record, no blob and one denied audit entry each. Removal: it fails without `CheckCapability` before the read. A second test gives `FinishConfigUpload` the same input directly.
- [ ] 2.3 SECURITY. A fault of the server leaves the version `pending`. Check: NEW `TestServerFaultKeepsTheUpload`: a blob store that fails one time, then the same bytes get 200. It also runs two requests at the same time, and the store fails for the slower one. The version ends as `uploaded`. An archive that the converter refuses ends it as `errored`, and the same bytes again get the same answer. A full storage gets 422 and leaves the version `pending`. Removal: a handler that ends the version for each error fails the test. Denial entry: the refused archive writes one.
- [ ] 2.4 No stored answer has the upload URL. Check: NEW `TestUploadURLIsNotStored` makes a configuration version two times with one `Idempotency-Key` header, and searches each table and each audit entry for the token. Today no handler of the TFE-compatible API uses the store of repeated requests, so the test passes with no guard. It stays so that a later use of that store must mark the route with `SecretAnswer`.
- [ ] 2.5 The plan names the file set of its configuration version. Check: the e2e step of the plan reads the digest of the job and of the version, and they are equal. The change `opentofu-remote-apply` gets the same task for the apply in the pull request that does this one.

## 3. Texts

- [ ] 3.1 The design of `cli-driven-remote-execution` and the comments in `internal/remoterun` and in the record of the file set say that the digest confirms no guess, and name the limit that stays. Today they say that it can confirm one. The design of that change also gets the order of the upload and the imports of the package from here. The docs page of remote plans still says that a person must change a leaked secret after a redaction, and says that the log of a proxy must not keep the path of an upload. Check: `git grep -n -i guess -- openspec internal docs` has no text that says that the digest of an upload confirms a guess, but for RFC 74, RFC 152 and this change.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings. An independent security review passes.
