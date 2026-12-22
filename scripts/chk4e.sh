cd /home/user/wt/sign-in-matrix
go test -tags e2e ./e2e/ -run '^(TestSignInMatrix|TestSignIn|TestLDAPSignIn|TestPasskeySignIn)$' -count=1 -timeout 60m; echo e2e exit $?
make docs-lint openspec-validate nolint-check files-check 2>&1 | tail -15; echo make done
golangci-lint run --allow-parallel-runners --timeout 30m -j 2 --build-tags e2e ./e2e ./internal/castest ./internal/proxytest 2>&1; echo lint exit $?
