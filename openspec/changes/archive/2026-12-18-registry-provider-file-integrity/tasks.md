## 1. Serve verified files

- [x] 1.1 Check the archive, checksums and signature before sending bytes. Test same length damage and incorrect archive sizes.
- [x] 1.2 Audit integrity refusals and read failures with the signed file limiter, and full spool pool refusals with the shared denial limiter. Test the HTTP error path, including the integrity refusal, and the spool bound.

## 2. Remember corruption across servers

- [x] 2.1 Persist each failed digest on the provider release in SQLite and PostgreSQL. Check file membership and the namespace fence in the transaction. Run the provider file flags case of TestRegistryConformance for invalid files and fences. TestProviderFileIntegrity checks the denial entry.
- [x] 2.2 Exclude flagged versions from the provider and mirror indexes. Both routes read committed rows on each request and send `Cache-Control: no-store`. There is no listing cache to invalidate. Run TestProviderFileIntegrity and TestCorruptProviderIndex.
- [x] 2.3 Verify exclusion after reopening both stores and isolation between namespaces with TestRegistryProviderFlagPersistence. Check two PostgreSQL connections and two registry adapters on one SQLite store.
- [x] 2.4 Verify both indexes after a failed provider download. The coordinator ran TestRegistryProviderFlagAcrossProcesses at 81706131f. Sequential SQLite processes and concurrent PostgreSQL 18 processes passed. Both indexes excluded the flagged version and kept the unaffected version.
- [x] 2.5 Verify the real OpenTofu download and subsequent version selection in the end-to-end suite. Main has it: `TestRegistryProviderIntegrityTofu` in `e2e/registry_provider_integrity_test.go` runs `tofu init` against a damaged archive (exit 1, archive 500 then 404) and `tofu init` in a fresh directory that selects the healthy version, on SQLite and PostgreSQL.

## 3. Refuse every file of a flagged release

- [x] 3.1 Add `ProviderFileFlags` to the store port with a conformance case for each dialect. The service reads it through `ServableRelease` and fails closed when the read fails.
- [x] 3.2 The registry download document and the mirror `{version}.json` read `ServableRelease` and answer 404 for a flagged release. Each refusal writes a denied audit entry with the reason. Run TestRegistryFlaggedDownloadDocuments and TestRegistryFileRefusal.
- [x] 3.3 `OpenFile` refuses each file of a flagged release, also an intact file and a signed address from before the flag. Run TestProviderFileIntegrity and TestProviderFlagsUnreadable.

## 4. Show the flag and its reason

- [x] 4.1 The management release document has `notServedReason` (`file_corrupt`, `not_indexed`, `key_removed`) and `corruptFiles`. Regenerate the API description. Run TestCorruptProviderIndex and TestListReleasesServed.
- [x] 4.2 `FlagProviderFile` writes one audit entry in the same transaction when it changes a row: the server is the actor, the reason is the digest mismatch and the change holds the digest. A repeat flag writes no entry.
- [x] 4.3 Document the behavior and the operator recovery in the private registry guide and the registry API reference.
- [x] 4.4 Follow-up: a route to clear a flag after an operator fixes the blob. This change has no such route. Moved out of this change to issue #5358. The private registry guide says that this release has no route to remove a flag.

## 5. Hardening

- [x] 5.1 The flag queries build the JSON key with `json_object` and `jsonb_build_object`, never with a JSON path. TestRegistryRawFileFlags stores hostile digests (dots, quotes, brackets, `$`) as literal keys at the SQL layer. The store also refuses a digest that is not a SHA-256.
- [x] 5.2 The flag write uses a context that the request cannot cancel, with a 5 second timeout. A failure logs the namespace, provider, version and digest with CR and LF removed.
- [x] 5.3 The baseline of each dialect has a CHECK on `corrupt_files`: a JSON object of at most 8192 bytes. TestRegistryRawFileFlags checks the CHECK.
- [x] 5.4 An end-to-end step drives the registry and mirror protocols without the OpenTofu binary: TestRegistryProviderFileFlag. Task 2.5 stays open for the run of the real OpenTofu binary.
