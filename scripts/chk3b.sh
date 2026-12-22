cd /home/user/wt/trusted-header-removal
S=/tmp/claude-0/s/555654994712/scratchpad
go build ./... && echo build ok
go test -p 1 -count=1 ./internal/headerauth
go test -count=1 -timeout 30m ./internal/api/server -run 'Header|Provider|SignIn|Route|Callback|Audit'
go test -count=1 -timeout 30m ./pkg/dustpan -run 'TrustedHeader|StoredProvider|SignIn|Gate|Route|APIDescription|Component|Maintenance|Start'
python3 $S/mut.py $S/m4.json
git status --short
make docs-lint openspec-validate nolint-check files-check 2>&1 | tail -15; echo make done
golangci-lint run --allow-parallel-runners --timeout 30m -j 2 ./internal/headerauth ./internal/api/server ./pkg/dustpan 2>&1; echo lint exit $?
