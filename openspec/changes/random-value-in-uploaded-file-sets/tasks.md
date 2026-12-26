# Tasks

Each guard task names its removal test. The removal test sends the hostile input straight to that layer and fails when the guard is removed.

## 1. The format

- [ ] 1.1 SECURITY. `Producer` with unexported fields, `UploadProducer`, the list of producers, and the field `salt`, in `internal/source/fileset/fileset.go` and `internal/source/fileset/convert.go`. Check: NEW `TestUploadDigestHidesTheContent` converts one archive two times and gets two digests. It fails on main. NEW `TestRandomSourceFails` stores nothing for a source that fails or ends early. Removal: a fixed value fails the first test. Denial entry: none, the converter has no caller of its own. The upload route writes the entry.
- [ ] 1.2 SECURITY. `Read` refuses the manifests of the design. Check: NEW `TestSaltFollowsTheProducer` with one row for each manifest, each with its own correct digest. Removal: each row fails without its check. Denial entry: none, a damaged set is an error of the server or of the launcher, and the step fails.
- [ ] 1.3 No error, log line or text form of `Set` and `Producer` has the value. Check: NEW `TestSaltStaysInTheManifest` formats each of them and searches for the value.

## 2. The upload

- [ ] 2.1 SECURITY. The handler compares a repeat with `body_mac` before the conversion. Check: NEW `TestRepeatedUploadKeepsItsFileSet`: the same body two times gives 200 two times and one record of a file set. Other bytes get 403, no record and one denied audit entry. Removal: without the compare, the test finds a second record.
- [ ] 2.2 Two uploads at the same time leave one live file set. Check: NEW `TestTwoUploadsLeaveOneFileSet` on SQLite and PostgreSQL. The file set that lost is redacted, with one audit entry that names the reason.
- [ ] 2.3 The plan and the apply name one file set. Check: the e2e step of the plan reads the digest of the job and of the configuration version, and they are equal. The apply change adds the same step for the apply.
- [ ] 2.4 SECURITY. The value is in no answer, log or audit entry. Check: the e2e step reads them all for one upload and searches for the value of the opened manifest.

## 3. Texts

- [ ] 3.1 The design of `cli-driven-remote-execution` and the comments in `internal/remoterun` and in the record of the file set say that the digest confirms no guess. Today they say that it can. The docs page of remote plans still says that a person must change a leaked secret after a redaction.

## 4. Definition of done

- [ ] 4.1 `make check` passes with zero findings. An independent security review passes.
