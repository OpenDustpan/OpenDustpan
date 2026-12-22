## 1. Port and conformance

- [x] 1.1 Embed `installation.MinimumChecker` in `installation.InstanceStore` and `backup.RestoreLive`; call the check in the restore worker with no type assertion.
- [x] 1.2 Add `storetest.RunBinaryMinimum` and run it in both SQL adapters.

## 2. Fail closed at start

- [x] 2.1 Refuse a namespace store without the check of the binary minimum in the readiness probe and in the restore start check, with `ErrMissingOption`. A readiness check with no checker fails.
- [x] 2.2 Refuse a nil maintenance service and a store without restore rows at the start of the store check service; the admit steps refuse nil inputs.
- [x] 2.3 Refuse an inventory reader that does not count the blob purge records.

## 3. Check

- [x] 3.1 A test sends the hostile input to each layer, and each guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.
