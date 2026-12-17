## 1. Serve verified files

- [x] 1.1 Check the archive, checksums and signature before sending bytes. Test same length damage and incorrect archive sizes.
- [x] 1.2 Audit integrity refusals and read failures with the signed file limiter, and full spool pool refusals with the shared denial limiter. Test the HTTP error path, including the integrity refusal, and the spool bound.

## 2. Remember corruption across servers

- [ ] 2.1 Add persistent corrupt file flags to the registry store and both database implementations. The current download path can refuse a file but cannot persist its condition.
- [ ] 2.2 Exclude affected versions from provider and mirror indexes and invalidate cached listings when a file is flagged.
- [ ] 2.3 Verify exclusion after restart and across servers with SQLite and PostgreSQL, including isolation between namespaces.
