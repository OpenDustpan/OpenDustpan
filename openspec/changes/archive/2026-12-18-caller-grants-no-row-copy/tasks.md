## 1. Change

- [x] 1.1 Move the mapping of one export row to `reviewRow` in both adapters.
- [x] 1.2 Map each caller-grants row in place, with no copy of the page.

## 2. Check

- [x] 2.1 `BenchmarkCallerGrants` on both dialects, before and after, with benchstat in the pull request.
- [x] 2.2 The access review and caller-grants conformance tests pass on both dialects.
- [x] 2.3 The membership source check still fails a row with an unknown source (mutation check in the pull request).
