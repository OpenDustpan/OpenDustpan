## 1. Show the effective values

- [x] 1.1 Declare the effective value as the default of the four size limits and regenerate the reference. Test: `go test ./internal/cli/`.
- [x] 1.2 Pin each declared default to its domain constant. Test: `go test ./internal/cli/ -run SizeLimitDefaults`.
- [x] 1.3 Update the flag default test of `serve`. Test: `go test ./cmd/opendustpan/ -run ServeSizeFlagDefaults`.
