## 1. Serve verified files

- [x] 1.1 Check the archive, checksums and signature before sending bytes. Test same length damage and incorrect archive sizes.
- [x] 1.2 Audit integrity refusals and read failures with the signed file limiter, and full spool pool refusals with the shared denial limiter. Test the HTTP error path, including the integrity refusal, and the spool bound.

## 2. Remember corruption across servers

- [x] 2.1 Persist each failed digest on the provider release in SQLite and PostgreSQL. Check file membership and the namespace fence in the transaction. Run the provider file flags case of TestRegistryConformance for invalid files and fences. TestProviderFileIntegrity checks the denial entry.
- [x] 2.2 Exclude flagged versions from the provider and mirror indexes. Both routes read committed rows on each request and send `Cache-Control: no-store`. There is no listing cache to invalidate. Run TestProviderFileIntegrity and TestCorruptProviderIndex.
- [x] 2.3 Verify exclusion after reopening both stores and isolation between namespaces with TestRegistryProviderFlagPersistence. Check two PostgreSQL connections and two registry adapters on one SQLite store.
- [ ] 2.4 Verify the indexes through separate server processes after a failed download. SQLite permits one store per file. Check sequential server starts for SQLite and concurrent servers for PostgreSQL.
- [ ] 2.5 Verify the real OpenTofu download and subsequent version selection in the end-to-end suite.
