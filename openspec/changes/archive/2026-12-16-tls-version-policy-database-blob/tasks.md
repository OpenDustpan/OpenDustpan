## 0. Check against the code first

- [x] 0.1 Check the code first in `internal/store/postgres/postgres.go` and `pkg/blob/s3/store.go`. Read each fact of "What main lacks" and run its proof command. Check: the pull request body lists the differences between this text and the code.

## 1. Failing tests

Each security test below sends hostile input to one layer, as if the other layers failed (ADR 250). Each guard has a mutant: remove the guard and the named test fails. The pull request body lists each mutant and the test that kills it. The pull request holds security code and gets the Opus security review (rev2) on the exact head before it is queued. A new push needs a new verdict.

- [x] 1.1 SECURITY. Write `TestPoolTLSUsesPolicy` in the NEW file `internal/store/postgres/tls_policy_internal_test.go`. Rows:
  - One host with `sslmode=verify-full` and the zero policy. Result: TLS 1.3.
  - The same with a key for the host. Result: TLS 1.2.
  - Two hosts with a key for the second host only.
  - A host in upper case with a lowercase key.
  - Sslmode prefer. Result: the plain fallback stays with no TLS configuration.
  Check: each TLS 1.3 row fails on main, because `rg -n 'tls\.Version|tlspolicy' internal/store/postgres --glob '*.go'` prints nothing. Mutant: the loop over the fallback hosts removed, and the two hosts row fails.
- [x] 1.2 SECURITY. Write `TestOpenRefusesTLS12ByDefault` in the NEW file `internal/store/postgres/tls_policy_test.go`. A local TLS listener with the maximum version TLS 1.2 forwards to the test database. The zero policy gives an error with the version sentinel of the core change, the host and port, and the setting --tls12-destinations. A key gives a store that opens. Check: the refusal row fails on main. Mutant: the wrap removed (the error row fails).
- [x] 1.3 SECURITY. Write `TestS3ClientUsesPolicy` in the NEW file `cmd/opendustpan/s3_tls_policy_test.go` and `TestNilClientUsesTLS13` in the NEW file `pkg/blob/s3/tls_default_test.go`. Each uses a test server with the maximum version TLS 1.2. Check: the refusal rows fail on main, because `pkg/blob/s3/store.go:147` uses the default client. Mutant: the version from the policy replaced with TLS 1.2 (the default row fails).

## 2. Implementation

- [x] 2.1 SECURITY. In `internal/store/postgres/postgres.go`, add the NEW option `WithTLSPolicy` and an unexported field for the policy on the store. In the open function, after the options, set the minimum version of each TLS configuration. This covers the main host and each fallback host that has one. Use the policy for its host and port in lowercase. Wrap the error of the first connection with the wrap function of the core change. Check: the tests of tasks 1.1 and 1.2 pass.
- [x] 2.2 In `pkg/dustpan/builtin_stores.go`, keep the policy that the start builds on the store configuration. Append the NEW option `postgres.WithTLSPolicy` to the store options. Check: `go build ./...` passes. `TestServerDatabaseUsesPolicy` in the NEW file `pkg/dustpan/tls_policy_database_test.go` passes.
- [x] 2.3 SECURITY. In `cmd/opendustpan/main.go`, add the NEW unexported field `tls` to the S3 store configuration and set it from the policy in both literals. Add the NEW function `s3HTTPClient` in the NEW file `cmd/opendustpan/s3client.go`, and pass its client to the S3 open function in place of nil. Set the field in the literals of `cmd/opendustpan/main_test.go`. Check: the test of task 1.3 for the server passes.
- [x] 2.4 SECURITY. In `pkg/blob/s3/store.go`, use a client with the minimum version TLS 1.3 when the caller gives no client. Update the doc comments of the two constructors. The callers `load/blobstore.go`, `cmd/s3bench/s3raw.go` and `e2e/blobs.go` need no change. No route: the test calls the S3 store constructors only. Check: the test of task 1.3 for the package passes, and `go vet -tags e2e ./...` passes.
- [x] 2.5 Add the database and the blob store to the list of covered connections on the reference page `docs/reference/tls.md` (NEW in the change tls-version-policy-core). Add one sentence: `sslmode=prefer` and sslmode allow may connect without TLS, so use `sslmode=verify-full`. Check: `make docs-lint` passes.
- [x] 2.6 Run the fast checks of the change with `make test-changed`. It covers `internal/store/postgres/postgres.go` and the other files of this change. Check: it passes. The pull request body lists each mutant and the test that kills it.
- [x] 2.7 SECURITY. Refuse a database URL that can fall back to plain text (`sslmode=prefer`, `allow`, or no `sslmode`) in `serve`, `host create-temp-admin`, `dustpan.OpenStore` and `postgres.Open`, with the text of the requirement `postgres-tls-no-silent-fallback` of the change `postgres-tls-by-default`. Write the hostile test of each layer. Check: each test fails when the check of its layer is removed.
- [x] 2.8 SECURITY. Give `host create-temp-admin` the flags `--allow-tls12` and `--tls12-destinations`, build the policy with the function of `serve`, and pass it to the open. Write `TestHostCreateTempAdminTakesTheTLSSettings` with a TLS 1.2-only database. Check: the key row fails when the command does not pass the policy.
- [x] 2.9 Name each host that requires TLS 1.3 in a version refusal of a URL with two or more such hosts. Keep the store option of `WithStoreTLSPolicy` when the server has its own policy. Set `sslmode=disable` in the URL of the Compose file and in the test URLs of the guides.
