## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main lacks" and run its proof command. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard it covers has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request of this change holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [ ] 1.1 SECURITY. Write the hostile tables for the limit, one for each layer, in NEW files pkg/setting/list_limit_test.go (service: a value over 4096 bytes, a value of exactly 4096 bytes, a list of 64 IPv6 entries in the longest form) and pkg/store/storetest/list_limit.go (port adapter: a row of 4097 bytes written straight to the settings table is refused by the table check in both dialects). The HTTP row (a `PATCH` of 4097 bytes gives 400 and names the limit) goes into the existing table of internal/api/server/settings_test.go. Check: each NEW table fails on main, because a string value holds at most 1024 bytes (`pkg/setting/setting.go:85`), and each guard has a mutant: the limit raised by one, and the table check removed.

## 2. Implementation

- [ ] 2.3 Apply the limit of 4096 bytes to the list keys (owner decision 11): add a limit field to `setting.Declaration` (`pkg/setting/setting.go:172`), set it on the installation list key in `pkg/ipallow/settings.go`, and edit the `settings` check in both baselines in place (`internal/store/sqlite/migrations/0168_baseline.sql:1580` and `internal/store/postgres/migrations/0168_baseline.sql:1467`). The 400 names the limit that failed. Check: a list of 64 IPv6 entries in the longest form is stored in both dialects, and a value over 4096 bytes gives 400. The new field `Limit` of `setting.Declaration` lands first in a mechanical preflight pull request (the type change and a type-aware fixer that fills each non-empty literal with the zero value, because a struct literal of this type sits in more than 10 files). This change starts after the preflight is on main, and its files list does not name those literals. Check: a list of 64 IPv6 entries in the longest form is stored in both dialects, and a value over 4096 bytes gives 400. The key `ipAllowlist.namespace` gets the same limit in the change `ip-allowlists-namespace-key`.
- [ ] 2.2 Run the fast checks of the change with `make test-changed`. It covers `pkg/setting/setting.go` and the other files of this change. Check: it passes. The pull request body lists each mutant and the test that kills it.
