## 1. Make the changed MAC always differ

- [x] 1.1 The test builds the changed MAC by a copy of the MAC with the first byte flipped. Check: `go test -race -count=500 -run 'TestKeySuites/PurposeKeys/AnErrorHoldsNoPartOfTheKeyOrTheMAC' ./internal/sessionkeysvc/...` passes.
