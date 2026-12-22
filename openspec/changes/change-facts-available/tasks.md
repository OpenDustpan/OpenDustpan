## 1. Tests first

- [x] 1.1 SECURITY. Add the conditions with no flag to the conformance case `check-refuses-unread-available` in pkg/gate/gatetest/run_engine.go. Check: `go test ./pkg/gate/cedargo/ -run TestConformance -count=1`
- [x] 1.2 Add the evaluation tests to pkg/gate/changeplanned_test.go. Check: `go test ./pkg/gate/ -run TestChangePlanned -count=1`
- [x] 1.3 Add the version rows to pkg/gate/cedargo/schema_minor_test.go. Check: `go test ./pkg/gate/cedargo/ -run TestSchemaMinorPerSubject -count=1`

- [x] 1.4 SECURITY. Add the conditions that use the whole context to the same conformance case, and the test of the schema version of each point of a change. Check: `go test ./pkg/gate/... -run "TestConformance|TestChangePointsSchema" -count=1`

## 2. Implementation

- [x] 2.1 Add the flag, and the flag of the changed paths, in pkg/gate/facts.go, pkg/gate/changeplanned.go and pkg/gate/cedargo/schema.go. Check: `go test ./pkg/gate/... -count=1`
- [x] 2.2 Set the version 1.1 in the starter pack of internal/gatepack. Check: `go test ./internal/gatepack -count=1`

## 3. Side effects

- [x] 3.1 Regenerate `internal/tools/sdksurface/api.txt` with its generator. The API description does not change, because no published route has the facts yet. Check: `make sdk-surface` and `go test ./pkg/dustpan -run TestAPIDescriptionGolden -count=1`
- [x] 3.2 Write ADR 456 and its change links. Check: `make docs-lint`

## 4. Definition of done

- [ ] 4.1 `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).
