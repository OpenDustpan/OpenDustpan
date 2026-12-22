## 1. Failing tests

- [x] 1.1 Add the hostile tables of the domain (`pkg/notify/filter_test.go`), the service (`internal/subscriptionsvc/filter_test.go`), the handler (`internal/api/notifications/filter_test.go`) and the codec (`internal/store/notifystore/notifystore_test.go`). Check: each table fails on main, where a filter entry is a text.
- [x] 1.2 Add the suite `notifytest.RunFilterObjects`. Check: it runs in both store packages.

## 2. Implementation

- [x] 2.1 `notify.ObjectEntry`, `Filter.Objects`, `Filter.Tools`, `Filter.Match` and the port `notify.FilterObjects`. Check: `go test ./pkg/notify/...`.
- [x] 2.2 The column `tools` and the JSON entries in the baseline of each dialect, the queries, the adapters, the backup columns and the portable description. Check: the store tests of both dialects with `-run 'Notification'`.
- [x] 2.3 The service reads each ID and shows the current reference. Check: `go test ./internal/subscriptionsvc/`.
- [x] 2.4 The handler, the error code `sink.subscription-object-not-found` and its denial entry. Check: `go test ./internal/api/notifications/`.
- [x] 2.5 The router reads the unit once and the dispatcher passes the port; the option `WithFilterObjects`. Check: `go test ./internal/notifydispatch/ ./pkg/dustpan/ -run 'Sink|Subscription|Notif'`.
- [x] 2.6 Regenerate the API description, the Go client golden file and the SDK surface. Check: `TestAPIDescriptionGolden`, `TestRenderGolden`, `go run ./cmd/sdksurface -write`.

## 3. User path

- [x] 3.1 The docs page `docs/reference/notification-destinations-api.md`. Check: `make docs-lint`.
- [x] 3.2 The e2e step in `e2e/notification_sinks_test.go`. Check: `go test -tags e2e -run TestNotificationSinksAPI ./e2e/`.
- [x] 3.3 Usability check: from the docs page, a person reads the unit ID from the inventory API and makes a subscription by ID; each error names what to do.

## 4. Check

- [x] 4.1 `make test-changed` and the checks of the pull request. Check: Confirmed by: CI
