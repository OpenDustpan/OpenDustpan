## 1. Failing tests first

- [x] 1.1 Conformance case: a rotation keeps the subscriptions and their deliveries. Check: `go test -run Notif ./internal/store/sqlite ./internal/store/postgres`.
- [x] 1.2 Service: the rotation, and one case for each refusal. Check: `go test -run SigningKey ./pkg/notify/sinks`.
- [x] 1.3 Dispatcher: a rotation during a send keeps the delivery. Check: `go test -run TestRotationDuringASendKeepsTheDelivery ./internal/notifydispatch`.
- [x] 1.4 API: the two routes, the replay, and no value in a later answer. Check: `go test -run SigningKey ./internal/api/notifications`.

## 2. Build

- [x] 2.1 `notify.Sink.SendsElsewhere` and `SigningKeyIDs`, used by both stores.
- [x] 2.2 `AddSigningKey` and `DeleteSigningKey` in `pkg/notify/sinks`.
- [x] 2.3 The routes, the error codes and the API description.
- [x] 2.4 The second read of the dispatcher.

- [x] 2.5 The notice `sink.signing-key-changed`. Check: the conformance case "a change of a signing key tells the administrators".
- [x] 2.6 The owner decided RFC 149. ADR 444 records the decision.

## 3. A user can reach it

- [x] 3.1 E2e: the receiver moves to the new key, on both stores: `e2e/job_notices_test.go`.
- [x] 3.2 Docs: `docs/guides/notification-destinations.md`, `docs/reference/notification-destinations-api.md` and `GLOSSARY.md`.
- [x] 3.3 The independent security review. Its findings are fixed.
