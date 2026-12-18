## 1. Build

- [x] Sort the map keys in `collectRandomTokens` and `walkConformanceTree`. Check: `go test -race -count=20 -run TestRevealConformanceTokenOrderIsFixed ./pkg/workspace` passes.
- [x] Add `TestRevealConformanceTokenOrderIsFixed`. Check: it fails when the sort is removed.
- [x] Limit the text of `checkRefusedAgreement` to one instance. Check: `golangci-lint run ./pkg/workspace/...` reports nothing.
