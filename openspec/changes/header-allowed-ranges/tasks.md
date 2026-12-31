## 1. Setting and checks

- [x] 1.1 SECURITY. Add `--header-allowed-ranges`, `DUSTPAN_HEADER_ALLOWED_RANGES` and `header.allowedRanges` with `egress.ParseAllowedRanges`, a check in `NewServer`, and the effective ranges in `header.allowedRanges` of the header provider answer. Check: `go test ./pkg/dustpan/ -run '^(TestHeaderOnAPrivateAddressIsRefusedByDefault|TestHeaderAllowedRanges|TestHeaderAllowedRangesNeverOpenOtherAddresses|TestHeaderAllowedRangesOpenNoCASURL|TestNewServerRefusesHostileHeaderRanges)$' -count=1` and `go test ./cmd/opendustpan/ -run '^TestServeRefusesHostileRanges$' -count=1` pass.
- [x] 1.2 SECURITY. Give the provider admin and the stored key client separate header egress ranges, with a defense-in-depth check at provider admin validation and the dial-time egress guard. Check: `go test ./pkg/session/ -run '^(TestProviderAdminHeaderAllowedRanges|TestProviderAdminCASRangesDoNotOpenAKeyURL)$' -count=1` and `go test ./pkg/dustpan/ -run '^(TestStoredProvidersHeaderAllowedRanges|TestStoredProvidersHeaderHasNoCASRanges)$' -count=1` pass.

## 2. Documentation and evidence

- [x] 2.1 Update `docs/guides/trusted-header-sign-in.md` and the generated configuration reference. Check: `make docs-lint` passes.
- [x] 2.2 Run the trusted-header matrix case against the real server binary on SQLite and PostgreSQL with the one-address private range. Check: the binary `TestSignInMatrix` header subtests pass on both stores.
- [ ] 2.3 SECURITY. Independent review of the exact head before the change is ready.
