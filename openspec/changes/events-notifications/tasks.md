## 1. Failing tests first

- [x] 1.1 Conformance cases of the notifications in `pkg/job/jobtest/notices.go`. Check: `go test -run 'TestJobConformance/notices' ./internal/store/sqlite ./internal/store/postgres`.
- [x] 1.2 A failed append fails the write. Check: `go test -run TestWritePathsFailWithoutTheirNotice ./internal/store/jobstore`.
- [x] 1.3 Each terminal state has a type. Check: `go test -run TestEachStateThatAPersonActsOnHasANotice ./internal/store/jobstore`.

## 2. Build

- [x] 2.1 Append in the three write paths of `internal/store/jobstore`.
- [x] 2.2 `AppendNotice` in `internal/store/sqlite` and `internal/store/postgres`.
- [x] 2.3 The type `job.blocked` in `pkg/notify/notify.go`.

## 3. A user can reach it

- [x] 3.1 E2e step with a receiver that checks each signature: `e2e/job_notices_test.go`, on both stores.
- [x] 3.2 Docs: `docs/guides/notification-destinations.md`, `docs/guides/chat-notifications.md` and `docs/reference/notification-destinations-api.md`.
