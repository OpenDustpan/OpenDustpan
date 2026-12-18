## 1. Failing test first

- [x] 1.1 Add the cases for timing lines and for other lines to the table test of `scopeNormalize` and add `TestScopeDropTimingLinesKeepsDifferences` in e2e/collection_grants_test.go. Check: `go test -tags e2e -run 'TestScopeNormalize|TestScopeDropTiming' ./e2e/` fails on main.

## 2. Implementation

- [x] 2.1 Add `scopeDropTimingLines` and call it in `scopeNormalize`. Check: the same command passes.

## 3. Definition of done

- [x] 3.1 Run the full check. Check: `make test-changed` reports no finding.
