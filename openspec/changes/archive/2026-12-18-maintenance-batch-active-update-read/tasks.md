## 1. Tests first

- [x] 1.1 Add the conformance case "active updates of a namespace are the running mutating ones" in pkg/store/storetest/updates.go. Check: `go test ./internal/store/sqlite -run Conformance` fails before the adapter method exists.

## 2. Definition of done

- [x] 2.1 Add `ActiveUpdatesInNamespace` to the port, both adapters, the service and the scan; remove the allowance from the round-trip growth rule. Check: `go test ./internal/servertest -run TestRoundTripsOfBackup` passes with PostgreSQL.
