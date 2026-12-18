## 1. Failing tests

- [x] 1.1 Add the service test for the removal between the two reads.
- [x] 1.2 Add the TFE-compatible handler test for the retry after a lost compare-and-swap.

## 2. Implementation

- [x] 2.1 Check the membership in the lock write of `LockForJobInCollection`.
- [x] 2.2 Use the membership of the read in the OpenTofu HTTP backend handler.

## 3. Check

- [x] 3.1 Each new check fails a test when removed.
- [x] 3.2 `make test-changed` passes.
