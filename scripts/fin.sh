S=/tmp/claude-0/s/555654994712/scratchpad; . $S/goenv.sh
cd /home/user/wt/mfa-route; echo "== route $(git log --oneline -1)"; golangci-lint run --allow-parallel-runners --timeout 25m ./pkg/setting ./pkg/dustpan ./internal/api/server ./internal/localusersvc 2>&1 | rg -v level=warning
cd /home/user/wt/mfa-fresh; echo "== fresh $(git log --oneline -1)"; golangci-lint run --allow-parallel-runners --timeout 25m ./pkg/setting ./pkg/dustpan ./internal/api/server ./internal/localusersvc 2>&1 | rg -v level=warning
semgrep scan --error --metrics=off --disable-version-check --quiet --x-ignore-semgrepignore-files --config .semgrep $(git diff --name-only origin/main...HEAD | rg '\.go$'); echo "semgrep $?"
go run ./cmd/sdksurface >/dev/null; echo "sdksurface $?"
make clients-check openspec-validate 2>&1 | tail -4
go test ./pkg/setting/... ./internal/api/server ./internal/api/apidesc ./internal/clientgen/... ./internal/localusersvc ./internal/tools/... ./internal/cli ./cmd/opendustpan ./pkg/dustpan ./internal/lockwatchsvc ./pkg/access 2>&1 | rg -v 'no test files'
cd /home/user/wt/mfa-route; echo "== route tests"; go test ./pkg/setting/... ./internal/api/server ./internal/api/apidesc ./internal/clientgen/... ./pkg/dustpan 2>&1 | rg -v 'no test files'
echo DONE
