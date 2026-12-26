## 1. Failing tests first

- [ ] 1.1 Conformance: `Redeliver` returns the stored delivery. Check: `go test -run WiredSinkStoreConformance ./internal/store/sqlite ./internal/store/postgres`.
- [ ] 1.2 API: the history and the answer show the new host after a URL change that the creator approved, and never the path of the URL. Check: `go test -run TestRedeliverShowsTheHost ./internal/api/notifications`.
- [ ] 1.3 API: no host for an `email` destination, for a deleted destination and for a delivery that cannot be sent again. Check: `go test -run TestHistoryWithoutAHost ./internal/api/notifications`.

## 2. Build

- [ ] 2.1 `Redeliver` returns the delivery in both stores and in `internal/subscriptionsvc`. Check: 1.1.
- [ ] 2.2 `sinkHost` in the two routes and in the API description. Check: 1.2 and 1.3.
- [ ] 2.3 The e2e step of the redelivery reads `sinkHost`. Check: `make e2e` runs `e2e/chat_delivery_test.go`.
- [ ] 2.4 `docs/guides/notification-destinations.md` and `docs/reference/notification-destinations-api.md`. Check: `make docs-lint`.
