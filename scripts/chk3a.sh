cd /home/user/wt/trusted-header-sign-in
S=/tmp/claude-0/s/555654994712/scratchpad
. $S/storerun.sh
go build ./... && go vet -tags e2e ./e2e/ && echo build ok
go test -p 1 -count=1 -timeout 30m ./internal/proxytest ./internal/headerauth ./internal/casauth ./internal/signinsvc ./internal/errcode/... ./internal/store/codec ./pkg/principal ./pkg/session/... ./pkg/backup/...
go test -count=1 -timeout 30m ./internal/api/server -run 'Header|CAS|Provider|SignIn|Step|Route|Callback'
go test -count=1 -timeout 30m ./pkg/dustpan -run 'StoredProvider|Prune|SignIn|Schedule|Sweep|SameSettings|APIDescription|Provider'
go test -count=1 -timeout 60m ./internal/store/sqlite -run "$STORE_RUN"
go test -count=1 -timeout 60m ./internal/store/postgres -run "$STORE_RUN"
go run ./cmd/sdksurface; echo sdksurface $?
sqlc diff; echo sqlc diff $?
make docs-lint openspec-validate nolint-check files-check 2>&1 | tail -15; echo make done
