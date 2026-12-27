## 1. Namespace ID publication

- [x] 1.1 Record RFC 153 first and ADR 473 with the owner decision. Check the ADR index.
- [x] 1.2 Publish a provider and module under the ID of Team_A. Check TestPublishByNamespaceID including refusal and retry.
- [x] 1.3 Check exact denial audit and identity guards on both version routes.
- [x] 1.4 Run TestRegistryTofuInit and TestRegistryModuleTofuInit with Team_A on SQLite.
- [ ] 1.4a Repeat on PostgreSQL.
- [x] 1.5 Run make docs-lint and make openspec-validate.
- [ ] 1.6 Confirm a clean make check and full e2e run.
