## 1. Service

- [x] 1.1 Add `gate.HeldLockChanges` and the check of the changes of the caller in `ConfigService.PutGate`. Check: `TestPutGateNamesTheHeldLocks` and `TestPutGateRefusesHeldLocksThatAreNotValid` pass, and fail when the key check, the line check or the append is removed.

## 2. Route

- [x] 2.1 Read the held tool locks of the scope for a gate at `state.write` and answer 409 `gate.held-locks` with `heldLocks` without `acceptHeldLocks`. Check: `TestGateSaveWithHeldLocks` passes, and fails when the refusal or the decision point check is removed.
- [x] 2.2 Fail closed when the locks cannot be read. Check: `TestGateSaveFailsClosedWhenLocksCannotBeRead` fails when the read error is dropped.
- [x] 2.3 Match the units of each level of scope. Check: `TestInScopeMatchesEachLevel` fails when the collection or the unit ID check is removed.
- [x] 2.4 Add the code to the catalog and the field to the error body, and regenerate the API description (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and the SDK surface (`go run ./cmd/sdksurface -write`).

## 3. User path

- [x] 3.1 E2e step `TestGateSaveWithHeldLocks` in `e2e/gate_held_locks_test.go`: the real OpenTofu CLI applies through the HTTP backend, a client holds the lock, the save answers 409, the save with the flag answers 200, and after the unlock a save needs no flag.
- [x] 3.2 Document the rule in `docs/reference/gate-config-api.md` and `docs/guides/state-write-gates.md`. Check: `make docs-lint` passes.
- [ ] 3.3 The console shows the held locks before a save (ADR 335 decision 6). Left open: this work is in the repository `OpenDustpan/console`. On 21 December 2026 (2d571c9) the console has no page that saves a gate, so the page that adds the save must show the held locks. Issue: #5550.

## 4. Definition of done

- [x] 4.1 Run `make test-changed`. Check: exit 0.
- [x] 4.2 Run `make check` with zero findings. Confirmed by: CI.
